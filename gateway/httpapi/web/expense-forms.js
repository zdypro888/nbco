import { openForm, formBusy, formTool } from "./team.js";
import { publishedGuidance, reviewSummary } from "./expense-review.js";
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
      const values = new FormData(form);
      formBusy(dialog,true);
      const args = await read(values,event.submitter?.value);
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

export function expenseDetail(e, ui) {
  const {esc,icon,signal,amount,statuses,me} = ui;
  const active = e.status!=="void", pending = e.status==="pending", own = e.owner_id===me.id;
  const has = kind => e.checks?.some(c=>c.kind===kind);
  const canEdit = own && active && !e.refund_of && !Number(e.refunded);
  const canConfirm = pending && !(own ? has("resubmitted") : has("returned"));
  const facts = [["经办人",e.owner],["商家",e.merchant],["发票号码",e.invoice_no],["发票代码",e.invoice_code],
    ["用途",e.purpose],["累计退款",e.refunded],["处理说明",e.explanation],["处理人",e.reviewer]];
  const guidance = publishedGuidance(ui.policies,e.category);
  const files = e.file_id ? [e,...(e.proofs||[])] : [];
  const choices = [];
  if (canConfirm) choices.push(["confirm",own&&has("returned")?"补充并提交复核":"确认已付并入账"]);
  if (own && pending && e.matches?.length && !has("returned") && !has("resubmitted")) choices.unshift(["merge","补到已有费用"]);
  if (pending && !own && !has("returned")) choices.push(["return","退回补充"]);
  if (own && active && !e.refund_of && files.length<8) choices.push(["attach","补充凭据"]);
  if (own && e.status==="posted" && !e.refund_of && Number(e.refunded||0)<Number(e.total)) choices.push(["refund","登记已到账退款"]);
  if (active && (own || me.is_superadmin) && !Number(e.refunded)) choices.push(["void","作废这笔"]);
  const dialog = dialogFor(`费用 #${e.id} · ${statuses[e.status]}`,`
    <div class="ex-detail">
      <div><strong>${esc(e.currency)} ${e.refund_of?"−":""}${amount(e.total)}</strong><span>${esc(e.date)} · ${esc(e.category)}</span></div>
      ${e.checks?.length ? `<section class="ex-checks ${pending?"active":""}"><strong>${pending?"请核对以下事项":"原核对事项"}</strong>
        ${e.checks.map(c=>`<p>${esc(c.question)}</p>`).join("")}
        ${e.prior_explanation?`<p>仅供参考 · ${esc(e.prior_explanation)}</p>`:""}
        ${pending && !e.refund_of ? '<button class="ex-link" type="button" data-ask>AI 拟一条追问</button><p data-answer aria-live="polite" hidden></p>' : ""}</section>`:""}
      ${guidance.length?`<section class="ex-checks"><strong>当前制度参考</strong>${guidance.map(p=>`<p>#${p.id} ${esc(p.body)}${p.settings && p.body!==reviewSummary(p.settings) ? " · "+esc(reviewSummary(p.settings)) : ""}</p>`).join("")}</section>`:""}
      <div class="ex-lines">${e.items.map(i=>`<div>
        <strong>${esc(i.name)}</strong><span>${esc([i.spec, i.quantity && i.quantity+i.unit].filter(Boolean).join(" · "))}</span>
        <b>${e.refund_of?"−":""}${amount(i.amount)}</b></div>`).join("")}</div>
      <dl>${facts.filter(([,v])=>v).map(([k,v])=>`<dt>${k}</dt><dd>${esc(v)}</dd>`).join("")}</dl>
      ${files.map(f=>`<button class="btn ex-original" type="button" data-file="${f.file_id}" data-filename="${esc(f.filename)}">${icon("download")}<span>${esc(f.filename)}</span></button>`).join("")}
      <details class="ex-history"><summary>核对与修改记录 · v${e.revision}</summary><div></div></details>
      <div role="alert" class="form-error"></div>
    </div>
    ${choices.length?`<form autocomplete="off"><fieldset>
      <div class="ex-options">${choices.map(([key,label])=>`<button type="button" class="ex-link" data-op="${key}" aria-pressed="false">${label}</button>`).join("")}
      ${canEdit?'<button type="button" class="ex-link" data-correct>更正明细</button>':""}</div>
      <div class="ex-action"></div><div role="status"></div>
    </fieldset></form>`:""}`,signal);
  for (const btn of dialog.querySelectorAll("[data-file]")) btn.onclick = () =>
    ui.downloadResource(`/api/expenses/${e.id}/proofs/${btn.dataset.file}`,btn.dataset.filename,btn);
  const ask = dialog.querySelector("[data-ask]");
  if (ask) ask.onclick = async () => {
    const answer = dialog.querySelector("[data-answer]");
    answer.hidden = false;
    answer.textContent = "正在结合明细拟定追问…";
    ask.disabled = true;
    try {
      const result = await formTool(ui.invoke)("suggest_expense_question", {
        id:e.id, revision:e.revision, scope:own ? "mine" : "team",
      });
      if (!signal.aborted && dialog.open) {
        answer.textContent = "建议追问（尚未发送） · "+result.data.question;
        ask.textContent = "换一种问法";
      }
    } catch (err) {
      answer.textContent = err.message;
    } finally { ask.disabled = false; }
  };
  const history = dialog.querySelector(".ex-history");
  history.ontoggle = async () => {
    if (!history.open || history.dataset.ready) return;
    const body = history.querySelector("div");
    body.textContent = "读取中…";
    try {
      const list = await ui.api(`/api/expenses/${e.id}/history`,{signal});
      const labels = {record:"登记",attach:"补充凭据",merge:"合并",return:"退回",refund:"更新退款",correct:"更正",void:"作废",confirm:"确认",recheck:"重新核对"};
      body.innerHTML = list.map(({actor,action,at,note,entry:x})=>`<p><b>v${x.revision} · ${labels[action]||"更新"}</b> ${esc(actor)} · ${esc(new Date(at).toLocaleString())}<br>${esc(x.date)} · ${esc(x.currency)} ${x.refund_of?"−":""}${amount(x.total)} · ${statuses[x.status]} ${esc(note||x.explanation||"")}</p>`).join("");
      history.dataset.ready="1";
    } catch(err) {body.textContent=err.message;}
  };
  if (!choices.length) return;
  if (canEdit) dialog.querySelector("[data-correct]").onclick = () => {
    dialog.close(); expenseForm(e,ui,e.filename);
  };
  const slot = dialog.querySelector(".ex-action");
  let mode="", picked=null;
  const choose = action => {
    mode=action;
    picked=null;
    dialog.querySelectorAll("[data-op]").forEach(b=>b.setAttribute("aria-pressed",String(mode===b.dataset.op)));
    dialog.querySelector("[role=alert]").textContent="";
    let extra="";
    if (mode==="merge") extra=`<label class="field">保留哪一笔
      <select class="input" name="target" required><option value="">选择要补票的原费用</option>
      ${e.matches.map(m=>`<option value="${m.id}">#${m.id} · ${esc(m.date)} · ${esc(m.title)} · ${amount(e.total)}</option>`).join("")}</select></label>
      <p>凭据将补入所选费用。本条待核对记录将作废，原费用的金额和状态保持不变。</p>`;
    if (mode==="confirm" && has("similar")) extra=`<label class="ex-distinct"><input name="separate" type="checkbox" required> 我核实过，这是另一笔消费</label>`;
    if (mode==="attach") extra=`<p>只补充原件，金额和付款状态保持不变。</p>
      <input class="input" type="file" accept="${ui.receiptTypes}">
      <button type="button" data-library class="ex-link">从我的文件选择</button><span data-picked></span>`;
    if (mode==="refund") extra=`<p>仅登记实际收到的退款，不向商家发起请求。</p><div class="ex-grid">
      ${field(esc,"退款到账日期","refund_date",ui.today,`type="date" min="${e.date}" max="${ui.today}" required`)}
      ${field(esc,"到账金额 · "+esc(e.currency),"refund_amount","",decimal+' required maxlength="12"')}</div>`;
    if (mode==="void") extra="<p>作废后不再计入合计。原记录和凭据会保留。</p>";
    slot.innerHTML=extra+requiredReason+`<div class="ex-end"><button type="submit" class="btn ${mode==="void"?"danger":"primary"}" value="${mode}">${mode==="void"?"确认作废":choices.find(c=>c[0]===mode)[1]}</button></div>`;
    if (mode==="attach") {
      const input=slot.querySelector("input[type=file]");
      const label=slot.querySelector("[data-picked]");
      input.onchange=()=>{picked=null;label.textContent="";};
      slot.querySelector("[data-library]").onclick=()=>chooseReceipt(ui,f=>{
        picked=f;input.value="";label.textContent=f.name;
      },ui.receiptTypes);
    }
  };
  dialog.querySelectorAll("[data-op]").forEach(b=>b.onclick=()=>choose(b.dataset.op));
  if (pending && choices.some(c=>c[0]==="confirm")) choose(choices[0][0]);
  handleForm(dialog,ui,"review_expense",async (values,action)=>{
    if (!action || action!==mode) throw new Error("请先选择操作。");
    const args={id:e.id,revision:e.revision,action,reason:values.get("reason").trim()};
    if (!args.reason) throw new Error("请填写核对说明。");
    if (action==="confirm"&&values.has("separate")) args.separate=true;
    if (action==="merge") {
      const target=e.matches.find(m=>m.id===Number(values.get("target")));
      if (!target) throw new Error("请先选择原费用。");
      args.target_id=target.id;args.target_revision=target.revision;
    }
    if (action==="refund") Object.assign(args,{refund_date:values.get("refund_date"),refund_amount:values.get("refund_amount")});
    if (action==="attach") {
      const file=slot.querySelector("input[type=file]").files[0];
      if (!picked && !file) throw new Error("请先选择凭据。");
      if (!picked) picked={id:await ui.uploadProof(file,msg=>dialog.querySelector("[role=status]").textContent=msg)};
      args.file_id=picked.id;
    }
    return args;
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
      ${entry && e.items.length===1 && e.items[0].unit?`<label data-alias-choice hidden><input type="checkbox" name="remember_name"> 今后把同规格、单位、币种的「${esc(e.items[0].name)}」统一为新名称，仅对我的智能识别生效</label>`:""}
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
    const alias=dialog.querySelector("[data-alias-choice]");
    if(alias){
      const before=e.items[0],after=rows[0];
      alias.hidden=rows.length!==1||!after.name||after.name===before.name||after.spec!==(before.spec||"")||
        after.unit!==before.unit||dialog.querySelector('[name="currency"]').value.toUpperCase()!==e.currency;
      if(alias.hidden)alias.querySelector("input").checked=false;
    }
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
  dialog.querySelector('[name="currency"]').oninput=update;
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
    return {id:entry.id,revision:entry.revision,action:"correct",replacement:draft,remember_name:values.has("remember_name"),reason:values.get("reason").trim()};
  });
}
