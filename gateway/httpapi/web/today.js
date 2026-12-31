import { formTool, openForm, formBusy } from "./team.js";

const size = 6;
const marks = { task:"checks", followup:"bell", expense:"receipt", material:"folder", custom:"list" };

export function todayRows(page, later, offset, {icon,esc,fmtTime}, source = "") {
  const count = later ? page.later : page.total;
  const sources = page.sources || [];
  const rows = page.items.map((item,index)=>{
    const review = item.kind === "task" && item.status === "done";
    const when = item.until ? fmtTime(item.until)+" 再提醒" :
      review ? (item.submitted_at ? fmtTime(item.submitted_at)+" 提交" : "") :
      item.remaining ? "等待 "+item.remaining+" 项前置" :
      item.deadline ? (item.overdue?"已逾期 · ":"截止 ")+fmtTime(item.deadline) : "";
    return `<div class="day-line${review ? " review" : ""}">
      <button type="button" class="day-open" data-open="${index}">
        <span class="day-icon">${icon(review ? "checks" : item.kind === "task" ? "checkbox" : marks[item.kind] || "list")}</span>
        <span class="day-body"><span>${review ? '#'+esc(item.id)+' ' : ''}${esc(item.title||item.action)}</span><small class="${item.overdue?"is-overdue":""}">${esc(item.action)}${when?" · "+esc(when):""}</small></span>
        ${icon("chevron-right")}
      </button>
      ${later?`<button class="text-link" data-restore="${index}">恢复</button>`:
        `<select data-delay="${index}" aria-label="稍后提醒 · ${esc(item.title)}"><option value="">稍后</option><option value="1">1 小时后</option><option value="3">3 小时后</option><option value="24">明天此时</option><option value="choose">指定时间</option></select>`}
    </div>`;
  }).join("");
  return `<div class="section-head"><h2>${later?"稍后提醒":"今日待办"}</h2><span class="count">${count}</span><span class="spacer"></span>
    ${later || page.later?`<button class="text-link" data-later>${later?"返回今日 · "+page.total:"稍后 · "+page.later}</button>`:""}
    <button class="text-link" data-refresh>刷新</button>
    <button class="text-link" data-new-item>${icon("plus")}新建</button></div>
    ${sources.length ? `<label class="day-filter">待办来源
      <select data-day-source><option value="">全部</option>
      ${sources.map(s=>`<option value="${esc(s)}" ${s===source?"selected":""}>自建 · ${esc(s)}</option>`).join("")}</select></label>` : ""}
    ${rows||'<p class="form-hint">当前没有需处理的事项。</p>'}
    ${count>size?`<div class="day-pager"><button class="text-link" data-to="${offset-size}" ${offset===0?"disabled":""}>上一页</button>
      ${Math.floor(offset/size)+1} / ${Math.ceil(count/size)}<button class="text-link" data-to="${offset+size}" ${offset+size>=count?"disabled":""}>下一页</button></div>`:""}
    ${!later && !source && page.followup_hints>0 ? `<div class="day-line day-hints">
      <span>群聊线索 ${esc(page.followup_hints)} 条 · 未计入待办</span>
      <button type="button" class="text-link" data-hints>查看整理 ${icon("chevron-right")}</button></div>` : ""}
    <div class="form-error" role="alert"></div>`;
}

export function mountToday(root, owner, ui) {
  owner.stopToday?.();
  if (!root) return;
  const {api,invoke,open}=ui;
  const controller=new AbortController(),signal=controller.signal;
  const stop=()=>controller.abort();
  owner.stopToday=stop;
  const routeSignal=owner.controller.signal;
  routeSignal.addEventListener("abort",stop,{once:true});
  const send=formTool(invoke);
  let source="", later=false, offset=0, generation=0, page, busy=false;
  async function refresh() {
    if (signal.aborted || busy || !root.isConnected || document.hidden) return;
    const seq=++generation;
    try {
      const data=await api("/api/today?offset="+offset+"&later="+Number(later)+"&source="+encodeURIComponent(source),{quiet:true,signal});
      if (seq!==generation || signal.aborted) return;
      if (source && !data.total && !data.later) { source="";offset=0;return refresh(); }
      if (!data.items.length && offset) { offset=0;return refresh(); }
      if (!data.later && later) { later=false;offset=0;return refresh(); }
      const html=todayRows(data,later,offset,ui,source);
      root.hidden=!html;
      if(root.innerHTML!==html)root.innerHTML=html;
      page=data;
      ui.onToday?.(later ? [] : data.items);
    } catch {
      if (seq!==generation || signal.aborted) return;
      root.hidden=false;
      page=null;
      ui.onToday?.([]);
      root.innerHTML='<button class="text-link" data-refresh>重新读取今日待办</button>';
    }
  }
  owner.refreshToday = (reset=false) => {
    if (reset) {source=""; offset=0; later=false;}
    void refresh();
  };
  async function move(item,until) {
    if (busy || !item || signal.aborted) return;
    const {id,revision,kind}=item;
    const args={id,revision,kind,action:until?"later":"restore"};
    if(until)args.until=until;
    busy=true;generation++;
    root.setAttribute("aria-busy","true");
    try {
      await send("defer_day_item",args);
    } catch(err){
      if(!signal.aborted)root.querySelector('[role="alert"]').textContent=err.message;
      return;
    } finally {
      busy=false;root.removeAttribute("aria-busy");
    }
    void refresh();
  }
  root.onchange=event=>{
    const el=event.target;
    if (el.hasAttribute("data-day-source")) {
      source=el.value;offset=0;later=false;
      void refresh();
    }
    if (el.dataset.delay!=null && el.value && page) {
      const item = page.items[Number(el.dataset.delay)], choice = el.value;
      el.value="";
      if (choice === "choose") return pickReminder(signal,until=>move(item,until));
      void move(item,new Date(Date.now()+Number(choice)*3600000).toISOString());
    }
  };
  root.onclick=event=>{
    const button=event.target.closest("button");
    if (!button || busy || signal.aborted) return;
    const d=button.dataset;
    if ("hints" in d) return open({kind:"followup"});
    if ("newItem" in d) return open({kind:"custom",source});
    if (d.open!=null) return open(page.items[Number(d.open)]);
    if (d.restore!=null) return void move(page.items[Number(d.restore)]);
    if (d.later!=null) {later=!later;offset=0;}
    if (d.to!=null) offset=Number(d.to);
    void refresh();
  };
  owner.inbox?.changes.addEventListener("arrival",refresh,{signal});
  document.addEventListener("visibilitychange",refresh,{signal});
  const timer=setInterval(()=>{if (!root.contains(document.activeElement))void refresh();},60000);
  signal.addEventListener("abort",()=>{clearInterval(timer);routeSignal.removeEventListener("abort",stop);},{once:true});
  void refresh();
}

export async function openDayMaterial(id,owner,ui) {
  const {signal}=owner.controller;
  const {api,invoke,esc,fmtTime,downloadFile,canSelect,select,done}=ui;
  const dialog=openForm("处理材料",'<p role="status">正在读取…</p>',signal);
  const body=dialog.querySelector(".dialog-body");
  const send=formTool(invoke);
  try{
    const {material:m,revision}=await api("/api/today?material="+id,{signal,quiet:true});
    if(!dialog.open||signal.aborted)return;
    const files=m.files||[];
    body.innerHTML=`<fieldset>
      <h3>${esc(m.title||"待处理材料")}</h3>
      <p class="form-hint">${esc(fmtTime(m.created_at))} · ${esc(m.status==="needs_input"?"需要补充":"已收到")}</p>
      ${m.instruction?`<p>${esc(m.instruction)}</p>`:""}
      ${files.map((f,i)=>`<p><button class="text-link" data-file="${i}" data-filename="${esc(f.original_name)}">下载 ${esc(f.original_name)}</button></p>`).join("")}
      <p class="form-hint">标为已处理后，这条待办会移出清单。原文件仍在文件中心。</p>
      <div class="form-error" role="alert"></div>
      <div class="form-actions">
        <button class="btn" data-finish>已自行处理</button>
        ${canSelect&&files.length?'<button class="btn primary" data-select>加入分析并填写要求</button>':""}
      </div>
    </fieldset>`;
    body.onclick=async event=>{
      const button=event.target.closest("button");
      if(!button||signal.aborted||dialog.getAttribute("aria-busy")==="true")return;
      const d=button.dataset;
      if(d.file!=null)return downloadFile(files[Number(d.file)].id,button);
      if("select" in d){dialog.close();return select(files);}
      if(!("finish" in d))return;
      formBusy(dialog,true);
      try{
        await send("complete_material",{id,revision});
        if(!signal.aborted){dialog.close();done();}
      }catch(err){
        body.querySelector('[role="alert"]').textContent=err.message;
      }finally{formBusy(dialog,false);}
    };
  }catch(err){body.textContent=err.message;}
}

export function localDeadline(value) {
  if (!value) return "";
  const date = new Date(value);
  return new Date(date.getTime()-date.getTimezoneOffset()*60000).toISOString().slice(0,16);
}

function pickReminder(signal, submit) {
  const dialog = openForm("指定提醒时间",`<form><fieldset>
    <label class="field">本地时间<input class="input" name="until" type="datetime-local" required
      min="${localDeadline(Date.now()+60000)}" max="${localDeadline(Date.now()+31*86400000)}"></label>
    <p class="form-hint">可选择未来 31 天内的时间。原截止时间保持不变。</p>
    <button class="btn primary">稍后提醒</button>
  </fieldset></form>`,signal);
  dialog.querySelector("form").onsubmit = event => {
    event.preventDefault();
    const until = new Date(event.currentTarget.elements.until.value).toISOString();
    dialog.close();
    void submit(until);
  };
}

// Keep the original instant, including seconds and daylight-saving offsets,
// if the user has only edited text.
export function dayEdits(entry, title, note, deadline) {
  const edits = {};
  if (title.trim() !== (entry.title || "")) edits.title = title.trim();
  if (note !== (entry.note || "")) edits.note = note;
  if (deadline !== localDeadline(entry.deadline)) {
    if (deadline) edits.deadline = new Date(deadline).toISOString();
    else edits.clear_deadline = true;
  }
  return edits;
}

export async function openDayEntry(item, owner, {api,invoke,esc,fmtTime}) {
  const {signal} = owner.controller;
  const dialog = openForm(item.id ? "自建待办" : "新建待办",'<p role="status">正在读取…</p>',signal);
  dialog.classList.add("day-entry");
  const body = dialog.querySelector(".dialog-body");
  const send = formTool(invoke);
  const show = entry => {
    const closed = !!entry.closed_at;
    body.innerHTML = `<form><fieldset>
      ${entry.id ? `<p class="form-hint">${esc(entry.source)} · #${entry.id} · v${entry.revision}
        ${entry.external_key ? " · 外部编号 "+esc(entry.external_key) : ""}</p>` : ""}
      ${closed ? `<strong>${esc(entry.title)}</strong><p class="form-hint">已完成 · ${esc(fmtTime(entry.closed_at))}</p>` :
        `<label class="field">待办事项<input class="input" name="title" required maxlength="120" value="${esc(entry.title)}" placeholder="需要跟进什么？"></label>
          <label class="field">截止时间（本地时间，可选）<input class="input" name="deadline" type="datetime-local" value="${localDeadline(entry.deadline)}"></label>
          ${entry.id ? "" : `<label class="field">来源（可选）<input class="input" name="source" maxlength="32" value="${esc(entry.source)}" placeholder="个人"></label>`}
          <label class="field">私人备注（可选）<textarea class="textarea" rows="3" name="note" maxlength="2000"></textarea></label>`}
      <p class="form-hint">${closed ? "已从今日待办移出。" : "只有你可以查看。标题和来源可出现在自己的提醒和日报里。"}</p>
      <div class="form-error" role="alert"></div>
      <div class="day-entry-actions">
        ${entry.id && !closed ? '<button type="button" class="btn" value="complete">标为完成</button>' : ""}
        <button type="submit" class="btn primary" value="${closed?"reopen":entry.id?"update":"create"}">${closed?"重新打开":entry.id?"保存修改":"添加待办"}</button>
      </div>
    </fieldset></form>`;
    const form = body.querySelector("form"), fields = form.elements;
    const action = closed ? "reopen" : entry.id ? "update" : "create";
    if (!closed) fields.note.value = entry.note || "";
    const edits = () => closed ? {} : dayEdits(entry, fields.title.value, fields.note.value, fields.deadline.value);
    if (!closed && entry.id) {
      form.oninput = () => {
        const dirty = !!Object.keys(edits()).length;
        form.querySelector("[value=complete]").disabled = dirty;
        form.querySelector("[value=update]").disabled = !dirty;
      };
      form.oninput();
      form.querySelector("[value=complete]").onclick = () => save("complete");
    }
    form.onsubmit = event => {
      event.preventDefault();
      void save(action);
    };
    const save = async op => {
      if (dialog.getAttribute("aria-busy")==="true") return;
      if (op==="update" && !Object.keys(edits()).length) return;
      const data = entry.id ? {id:entry.id, revision:entry.revision} : {source:fields.source.value.trim()};
      if (op === "update" || op === "create") Object.assign(data,edits());
      const error = body.querySelector("[role=alert]");
      if ((op==="create" && !data.title) || data.title==="") {error.textContent="请填写待办标题。";return;}
      formBusy(dialog,true);
      try {
        const result = await send("save_day_item",{action:op,...data});
        if (!signal.aborted && dialog.open) {
          owner.refreshToday?.(op!=="complete");
          if (op==="complete") show({...entry,closed_at:result.data.closed_at,revision:result.data.revision});
          else dialog.close();
        }
      } catch(err) {error.textContent=err.message;}
      finally {formBusy(dialog,false);}
    };
  };
  try {
    const current = item.id ? await api("/api/today?item="+item.id,{signal,quiet:true}) : {source:item.source};
    if (dialog.open && !signal.aborted) show(current);
  } catch(err) {body.textContent=err.message;}
}
