import { openForm, formBusy, formTool } from "./team.js";
import { newDirectory, readDirectory, moveDirectory } from "./library.js";

function dialogFor(title,html,signal) {
  const dialog = openForm(title,html,signal);
  dialog.classList.add("ex-dialog");
  return dialog;
}

export function chooseReceipt({api,signal,esc,icon},choose,types) {
  const dialog = dialogFor("从我的文件选择",`
    <form class="ex-find"><input type="search" class="input" maxlength="128" placeholder="文件名或 #编号" aria-label="查找票据" autofocus>
    <button class="btn" type="submit">搜索</button></form>
    <div role="alert" class="form-error"></div>
    <div class="ex-library" aria-live="polite"></div>`,signal);
  const results = dialog.querySelector(".ex-library");
  const error = dialog.querySelector("[role=alert]");
  let request = 0;
  const list = async filter => {
    const generation = ++request;
    results.textContent = "正在读取个人文件…";
    error.textContent = "";
    try {
      const { files,page } = await readDirectory("files",filter,api);
      if (!dialog.open || generation !== request || signal.aborted) return;
      const candidates = files.filter(f => types.split(",").includes("."+f.original_name.toLowerCase().split(".").pop()));
      results.innerHTML = (candidates.map(f => `<button type="button" data-pick="${f.id}">${icon("receipt")}
        <strong>${esc(f.original_name)}</strong><small>#${f.id}</small></button>`).join("") || '<p>这一页没有可选的图片、PDF 或纯文本文件。</p>')+
        `<div class="ex-pager">
          <button class="btn" data-move="previous" ${page.previous.length ? "" : "disabled"}>上一页</button>
          <button class="btn" data-move="next" ${page.next ? "" : "disabled"}>下一页</button>
        </div>`;
      results.onclick = event => {
        const data = event.target.closest("button")?.dataset;
        if (data?.move) return void list(moveDirectory(page,data.move));
        const file = candidates.find(f => f.id===Number(data?.pick));
        if (!file) return;
        choose({ id:file.id,name:file.original_name });
        dialog.close();
      };
    } catch (err) {
      if (signal.aborted || generation!==request) return;
      results.textContent = "";
      error.textContent = err.message;
    }
  };
  dialog.querySelector("form").onsubmit = event => {
    event.preventDefault();
    void list(newDirectory({q:dialog.querySelector("input").value.trim()}));
  };
  void list(newDirectory());
}

const requiredReason = `<label class="field">核对说明
  <textarea class="textarea" rows="2" name="reason" required maxlength="500" placeholder="说明原因、实际用途或更正依据"></textarea></label>`;

function handleForm(dialog,ui,action,read) {
  const form = dialog.querySelector("form");
  const send = formTool(ui.invoke);
  const error = dialog.querySelector("[role=alert]");
  const info = dialog.querySelector("[role=status]");
  form.onsubmit = async event => {
    event.preventDefault();
    if (dialog.getAttribute("aria-busy")==="true") return;
    error.textContent = "";
    try {
      const args = read(new FormData(form),event.submitter?.value);
      formBusy(dialog,true);
      if (action==="record_expense") {
        const id = await ui.fileID(progress => info.textContent = progress);
        if (id) args.file_id=id;
      }
      ui.signal.throwIfAborted();
      info.textContent = "正在保存…";
      const result = await send(action,args);
      if (ui.signal.aborted) return;
      dialog.close();
      ui.saved(action,result);
    } catch (err) {
      if (ui.signal.aborted) return;
      info.textContent = "";
      error.textContent = err.message;
      formBusy(dialog,false);
      error.scrollIntoView({block:"nearest"});
    }
  };
}

export function expenseDetail(e,ui) {
  const { esc, icon, signal, amount, statuses, me } = ui;
  const active = e.status!=="void", pending = e.status==="pending";
  const edit = active && e.owner_id===me.id;
  const facts = [["经办人",e.owner],["商家",e.merchant],["发票号码",e.invoice_no],["发票代码",e.invoice_code],
    ["用途",e.purpose],["处理说明",e.explanation],["处理人",e.reviewer]];
  const dialog = dialogFor(`费用 #${e.id} · ${statuses[e.status]}`,`
    <div class="ex-detail">
      <div><strong>${esc(e.currency)} ${amount(e.total)}</strong><span>${esc(e.date)} · ${esc(e.category)}</span></div>
      ${e.checks?.length ? `<section class="ex-checks ${pending ? "active" : ""}"><strong>${pending?"请核对以下事项":"原核对事项"}</strong>
        ${e.checks.map(c=>`<p>${esc(c.question)}</p>`).join("")}</section>`:""}
      <div class="ex-lines">${e.items.map(i=>`<div>
        <strong>${esc(i.name)}</strong><span>${esc([i.spec, i.quantity && i.quantity+i.unit].filter(Boolean).join(" · "))}</span>
        <b>${amount(i.amount)}</b></div>`).join("")}</div>
      <dl>${facts.filter(([,v])=>v).map(([k,v])=>`<dt>${k}</dt><dd>${esc(v)}</dd>`).join("")}</dl>
      ${e.file_id ? `<button class="btn ex-original" type="button" data-filename="${esc(e.filename)}">${icon("download")}<span>${esc(e.filename)}</span></button>`:""}
      <div role="alert" class="form-error"></div>
    </div>
    ${active ? `<form autocomplete="off"><fieldset>
      ${edit ? `<button type="button" class="ex-link" data-correct>更正明细</button>`:""}
      <div class="ex-reason" ${pending?"":"hidden"}>${requiredReason}</div>
      <div role="status"></div>
      <div class="ex-end">
        <button type="button" class="ex-link ex-void" data-discard>作废这笔</button>
        ${pending ? '<button class="btn primary" value="confirm" type="submit">确认已付并入账</button>' : ""}
        <button class="btn danger" value="void" type="submit" hidden>确认作废</button>
      </div>
    </fieldset></form>` : ""}`,signal);
  const download = dialog.querySelector("[data-filename]");
  if (download) download.onclick = () => ui.downloadFile(e.file_id,download);
  if (!active) return;
  if (edit) dialog.querySelector("[data-correct]").onclick = () => {
    dialog.close();
    expenseForm(e,ui,e.filename);
  };
  const reason = dialog.querySelector(".ex-reason");
  const submit = dialog.querySelector("[value=confirm]");
  const discard = dialog.querySelector("[data-discard]");
  const accept = dialog.querySelector("[value=void]");
  const setMode = voiding => {
    reason.hidden = !pending && !voiding;
    const field = reason.querySelector("textarea");
    field.disabled = reason.hidden;
    field.placeholder = voiding ? "请说明作废原因，作废后保留记录并从合计移除" : "说明原因、实际用途或更正依据";
    discard.textContent = voiding ? "取消作废" : "作废这笔";
    accept.hidden = !voiding;
    if (submit) submit.hidden = voiding;
    if (voiding) field.focus();
  };
  setMode(false);
  discard.onclick = () => setMode(accept.hidden);
  handleForm(dialog,ui,"review_expense",(values,action) => {
    if (action !== (!accept.hidden?"void":"confirm") || (action==="confirm"&&!pending)) throw new Error("请先选择操作。");
    return {id:e.id, revision:e.revision, action, reason:values.get("reason").trim()};
  });
}

const decimal = 'inputmode="decimal" pattern="[0-9]+([.][0-9]{1,2})?"';
function field(esc,label,name,value="",attrs="") {
  return `<label class="field">${label}<input class="input" name="${name}" value="${esc(value)}" ${attrs}></label>`;
}
function lineFields(esc,item={}) {
  return `<div class="ex-edit-line">
    ${field(esc,"品名","name",item.name,'required maxlength="100"')}
    ${field(esc,"规格","spec",item.spec,'maxlength="80"')}
    ${field(esc,"数量","quantity",item.quantity,'inputmode="decimal" maxlength="12" pattern="[0-9]+([.][0-9]{1,3})?"')}
    ${field(esc,"单位","unit",item.unit,'maxlength="16"')}
    ${field(esc,"小计","amount",item.amount,decimal+' maxlength="12" required')}
    <button type="button" class="ex-link" data-delete>移除</button></div>`;
}

export function lineSum(values) {
  if (!values.length || values.some(s=>!/^\d{1,9}(\.\d{1,2})?$/.test(s))) return "";
  const sum = values.reduce((total,v)=>{
    const [whole,fraction=""] = v.split(".");
    return total+Number(whole)*100+Number(fraction.padEnd(2,"0"));
  },0);
  return `${Math.floor(sum/100)}.${String(sum%100).padStart(2,"0")}`;
}

export function expenseForm(entry,ui,filename) {
  const {esc,signal,today} = ui;
  const e = entry || {};
  const dialog = dialogFor(entry ? `更正费用 #${entry.id}` : "手动记账",`
    <form autocomplete="off"><fieldset>
      ${filename ? `<p>保留原件 · ${esc(filename)}</p>` : ""}
      <div class="ex-grid">
        ${field(esc,"发生日期","date",e.date || today,`type="date" min="1901-01-01" max="${today}" required`)}
        ${field(esc,"币种","currency",e.currency || "CNY",'maxlength="3" pattern="[A-Za-z]{3}" required list="ex-currencies"')}
        <datalist id="ex-currencies"><option>CNY</option><option>JPY</option><option>USD</option><option>EUR</option><option>HKD</option></datalist>
        ${field(esc,"费用分类","category",e.category,'maxlength="32" placeholder="未分类"')}
        ${field(esc,"商家","merchant",e.merchant,'maxlength="128"')}
        ${field(esc,"发票号码","invoice_no",e.invoice_no,'maxlength="64"')}
        ${field(esc,"发票代码","invoice_code",e.invoice_code,'maxlength="32"')}
      </div>
      ${field(esc,"工作用途","purpose",e.purpose,'maxlength="500"')}
      <div class="ex-top"><strong>品项明细</strong><button type="button" class="ex-link" data-add>＋ 添加品项</button></div>
      <div class="ex-edits">${(e.items || [{}]).map(i=>lineFields(esc,i)).join("")}</div>
      <div class="ex-grid ex-sum">${field(esc,"实付总额","total",e.total,decimal+' maxlength="12" placeholder="同明细合计"')}<output></output></div>
      ${entry ? requiredReason : ""}
      <div class="form-error" role="alert"></div><div role="status"></div>
      <div class="ex-end"><span>${entry ? "更正后会重新核对历史记录" : "仅填写已经支付的费用"}</span>
        <button type="submit" class="btn primary">${entry?"保存更正":"确认已付并登记"}</button>
      </div>
    </fieldset></form>`,signal);
  dialog.classList.add("ex-wide");
  const edits = dialog.querySelector(".ex-edits");
  const add = dialog.querySelector("[data-add]");
  const items = () => [...edits.children].map(line=>Object.fromEntries([...line.querySelectorAll("input")].map(i=>[i.name,i.value.trim()])));
  const update = () => {
    const rows = items();
    const total = lineSum(rows.map(i=>i.amount));
    dialog.querySelector("output").textContent = total ? "明细合计 "+ui.amount(total) : "";
    add.disabled = rows.length >= 24;
    edits.querySelectorAll("[data-delete]").forEach(btn=>btn.disabled=rows.length===1);
  };
  add.onclick = () => {
    edits.insertAdjacentHTML("beforeend",lineFields(esc));
    update();
    edits.lastElementChild.querySelector("input").focus();
  };
  edits.onclick = event => {
    const btn = event.target.closest("[data-delete]");
    if (!btn || edits.children.length<=1) return;
    btn.parentElement.remove();
    update();
  };
  edits.oninput = update;
  update();
  handleForm(dialog,ui,entry?"review_expense":"record_expense",values=>{
    const rows = items();
    const draft = {items:rows};
    for (const k of ["date","merchant","category","currency","invoice_no","invoice_code","purpose","total"]) draft[k]=values.get(k).trim();
    const sum = lineSum(rows.map(i=>i.amount));
    if (!sum || rows.some(i=>!i.name || !Number(i.amount) || Boolean(i.unit)!==Boolean(i.quantity))) throw new Error("请核对品名与小计，数量和单位应同时填写或留空。");
    if (draft.total && lineSum([draft.total])!==sum) throw new Error("实付总额和明细合计不同，请核对税费或折扣。");
    draft.total = sum;
    if (!entry) return {entry:draft};
    return {id:entry.id,revision:entry.revision,action:"correct",replacement:draft,reason:values.get("reason").trim()};
  });
}
