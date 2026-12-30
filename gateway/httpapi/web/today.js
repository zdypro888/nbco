import { formTool, openForm, formBusy } from "./team.js";

const size = 6;
const marks = { task:"checks", followup:"bell", expense:"receipt", material:"folder" };

export function todayRows(page, later, offset, {icon,esc,fmtTime}) {
  const count = later ? page.later : page.total;
  if (count===0 && !page.total && !page.later) return "";
  const rows = page.items.map((item,index)=>{
    const when = item.until ? fmtTime(item.until)+" 再提醒" :
      item.remaining ? "等待 "+item.remaining+" 项前置" :
      item.deadline ? (item.overdue?"已逾期 · ":"截止 ")+fmtTime(item.deadline) : "";
    return `<div class="day-line">
      <button type="button" class="day-open" data-open="${index}">
        <span class="day-icon">${icon(marks[item.kind])}</span>
        <span class="day-body"><span>${esc(item.title||item.action)}</span><small class="${item.overdue?"is-overdue":""}">${esc(item.action)}${when?" · "+esc(when):""}</small></span>
        ${icon("chevron-right")}
      </button>
      ${later?`<button class="text-link" data-restore="${index}">恢复</button>`:
        `<select data-delay="${index}" aria-label="稍后提醒 · ${esc(item.title)}"><option value="">稍后</option><option value="1">1 小时后</option><option value="3">3 小时后</option><option value="24">明天此时</option></select>`}
    </div>`;
  }).join("");
  return `<div class="section-head"><h2>${later?"稍后提醒":"今日待办"}</h2><span class="count">${count}</span><span class="spacer"></span>
    ${later || page.later?`<button class="text-link" data-later>${later?"返回今日 · "+page.total:"稍后 · "+page.later}</button>`:""}
    <button class="text-link" data-refresh>刷新</button></div>
    ${rows||'<p class="form-hint">当前没有需处理的事项。</p>'}
    ${count>size?`<div class="day-pager"><button class="text-link" data-to="${offset-size}" ${offset===0?"disabled":""}>上一页</button>
      ${Math.floor(offset/size)+1} / ${Math.ceil(count/size)}<button class="text-link" data-to="${offset+size}" ${offset+size>=count?"disabled":""}>下一页</button></div>`:""}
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
  let later=false, offset=0, generation=0, page, busy=false;
  async function refresh() {
    if (signal.aborted || busy || !root.isConnected || document.hidden) return;
    const seq=++generation;
    try {
      const data=await api("/api/today?offset="+offset+"&later="+Number(later),{quiet:true,signal});
      if (seq!==generation || signal.aborted) return;
      if (!data.items.length && offset) { offset=0;return refresh(); }
      if (!data.later && later) { later=false;offset=0;return refresh(); }
      const html=todayRows(data,later,offset,ui);
      root.hidden=!html;
      if(root.innerHTML!==html)root.innerHTML=html;
      page=data;
    } catch {
      if (seq!==generation || signal.aborted) return;
      root.hidden=false;
      page=null;
      root.innerHTML='<button class="text-link" data-refresh>重新读取今日待办</button>';
    }
  }
  async function move(index,hours) {
    if (busy || !page) return;
    const {id,revision,kind}=page.items[index];
    const args={id,revision,kind,action:hours?"later":"restore"};
    if(hours)args.until=new Date(Date.now()+hours*3600000).toISOString();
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
    if (el.dataset.delay!=null && el.value){const hours=Number(el.value);el.value="";void move(Number(el.dataset.delay),hours);}
  };
  root.onclick=event=>{
    const button=event.target.closest("button");
    if (!button || busy || signal.aborted) return;
    const d=button.dataset;
    if (d.open!=null) return open(page.items[Number(d.open)]);
    if (d.restore!=null) return void move(Number(d.restore),0);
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
