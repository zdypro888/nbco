import { uploadBatch, sendBatch } from "./uploads.js";
import { formTool, openForm, formBusy } from "./team.js";
import { reviewDialog, reviewSummary } from "./expense-review.js";
import { expenseDetail, expenseForm, chooseReceipt } from "./expense-forms.js";

const pageSize = 20;
const statuses = { posted: "已入账", pending: "待核对", void: "已作废" };
const receiptTypes = ".pdf,.jpg,.jpeg,.png,.webp,.bmp,.tif,.tiff,.txt";

export function newExpenses() {
  return { month: "", team: false, report: null, status: "", query: "", page: 0,
    text: "", file: null, busy: false, notice: "", open: null, send: null };
}

export function expensePath(view, excel = false) {
  const query = new URLSearchParams({ scope: view.team ? "team" : "mine" });
  if (view.month) query.set("month", view.month);
  if (excel) query.set("format", "xlsx");
  return "/api/expenses?" + query;
}

export async function loadExpenses(view, api, signal) {
  // Don't reload a stale snapshot in the middle of a form submission.
  if (view.saving) await view.saving;
  signal.throwIfAborted();
  view.report = null;
  const result = await api(expensePath(view));
  if (signal.aborted) return;
  view.report = result;
  view.month = result.months[2];
}

export function shiftMonth(month, n) {
  const [year, index] = month.split("-").map(Number);
  return new Date(Date.UTC(year, index - 1 + n, 1)).toISOString().slice(0, 7);
}

export function amount(v) {
  const [units, cents = "00"] = String(v).split(".");
  return units.replace(/\B(?=(\d{3})+(?!\d))/g, ",") + "." + cents.padEnd(2, "0");
}

function filterKey(text) {
  return String(text || "").normalize("NFKC").toLowerCase().replace(/\s/g, "");
}

export function expenseRows(view) {
  const query = filterKey(view.query);
  const rows = view.report.entries.filter(e => {
    if (view.status && e.status !== view.status) return false;
    if (!query) return true;
    return [`#${e.id}`, e.date, e.category, e.purpose, e.merchant, e.currency, e.total, e.owner, e.explanation,
      e.invoice_code, e.invoice_no, ...e.items.flatMap(i => [i.name, i.spec, i.unit])].some(v => filterKey(v).includes(query));
  });
  return rows.sort((a,b) => Number(b.status === "pending") - Number(a.status === "pending"));
}

function monthBar(v, { me, icon }) {
  const current = v.report.today.slice(0, 7);
  const [year, month] = v.month.split("-").map(Number);
  const [lastYear, lastMonth] = current.split("-").map(Number);
  const options = (count, map, selected, unit) => Array.from({length:count},(_,i)=>{
    const n = map(i);
    return `<option value="${n}" ${n===selected?"selected":""}>${n}${unit}</option>`;
  }).join("");
  return `<div class="ex-head">
    <h1>费用</h1>
    ${me.is_superadmin || v.report.can_review ? `<div class="ex-pick" role="group" aria-label="费用范围">
      <button data-scope="mine" aria-pressed="${!v.team}">我的</button>
      <button data-scope="team" aria-pressed="${v.team}">全公司</button></div>` : ""}
    <div class="ex-month">
      <button type="button" data-delta="-1" aria-label="上个月" ${v.month <= "1901-01" ? "disabled" : ""}>${icon("chevron-right")}</button>
      <select aria-label="费用年份">${options(lastYear-1900,i=>lastYear-i,year,"年")}</select>
      <select aria-label="费用月份">${options(year===lastYear?lastMonth:12,i=>i+1,month,"月")}</select>
      <button type="button" data-delta="1" aria-label="下个月" ${v.month >= current ? "disabled" : ""}>${icon("chevron-right")}</button>
    </div>
    <button type="button" class="btn ex-export" data-reconcile>${icon("checks")}流水对账</button>
    <button class="btn" data-export ${v.report.entries.length ? "" : "disabled"}>${icon("download")}导出 Excel</button>
  </div>`;
}

function totals(r, { esc, icon }) {
  const categories = r.totals.flatMap(t => Object.entries(t.categories || {})
    .sort((a,b) => Number(b[1]) - Number(a[1])).map(([key, sum]) =>
      `<div><span>${esc(key)}</span><b>${esc(t.currency)} ${amount(sum)}</b>
      ${Number(sum)>0 && Number(t.posted)>=Number(sum) ? `<meter min="0" max="${esc(t.posted)}" value="${esc(sum)}" aria-label="${esc(key)}占比"></meter>`:""}</div>`));
  return `<section class="ex-summary">
    <div class="ex-label">${r.team ? "公司" : "个人"}实付<span>已入账 ${r.posted} 笔</span></div>
    <div class="ex-numbers">${r.totals.length ? r.totals.map(t =>
      `<div><small>${esc(t.currency)}</small><strong>${amount(t.posted)}</strong></div>`).join("") :
      `<div><strong>0.00</strong></div>`}</div>
    ${categories.length ? `<details class="ex-cats"><summary>分类明细 ${icon("chevron-down")}</summary>${categories.join("")}</details>` : ""}
    ${r.pending ? `<button class="ex-pending" data-status="pending">${icon("clock")}<span>待核对 ${r.pending} 笔</span>
      <b>${r.totals.filter(t => Number(t.pending)).map(t => esc(t.currency)+" "+amount(t.pending)).join(" · ")}</b>${icon("chevron-right")}</button>` :
      `<div class="ex-clean">${icon("checks")}没有待核对的费用</div>`}
  </section>`;
}

function compose(v,{ esc,icon }) {
  return `<form class="ex-compose" autocomplete="off">
    <fieldset ${v.busy ? "disabled" : ""}>
      <div class="ex-top"><label for="ex-text">${icon("sparkles")}${v.team ? "为自己记一笔" : "记一笔"}</label>
        <button class="ex-link" type="button" data-manual>手动填写</button></div>
      <textarea id="ex-text" maxlength="2400" rows="2" placeholder="描述一笔支出或上传票据。比如今天开会买了 2 箱水，实付 80 元。">${esc(v.text)}</textarea>
      <div class="ex-file" ${v.file ? "" : "hidden"}>${icon("receipt")}<span>${esc(v.file?.name || "")}</span>
        <button type="button" data-remove aria-label="移除已选附件">${icon("x")}</button></div>
      <div class="ex-controls">
        <input type="file" accept="${receiptTypes}" hidden>
        <button type="button" class="ex-link" data-upload>${icon("file-upload")}上传票据</button>
        <button type="button" class="ex-link" data-library>${icon("folder")}文件库</button>
        <button class="btn primary" type="submit">${icon("check")}智能记账</button>
      </div>
    </fieldset>
    <div role="status" class="ex-feedback">${esc(v.busy ? "正在处理…" : v.notice)}</div>
    <div role="alert" class="ex-error"></div>
  </form>`;
}

function trendRows(r,{esc,icon}) {
  if (!r.trends.length) return "";
  return `<details class="ex-trends" open><summary>${icon("activity")}购买量增加 · ${r.trends.length} 项 <small>与对比期内最高月购买量比较</small>${icon("chevron-down")}</summary>
    <div>${r.trends.map(t => `<div class="ex-trend"><strong>${esc(t.name)} <small>${esc([t.category,t.spec,t.currency].filter(Boolean).join(" · "))}</small>
      ${t.history_months ? `<small class="ex-baseline">前 ${t.history_months} 个月最高 ${esc(t.prior_peak)}${esc(t.unit)} · 提醒涨幅 ${t.quantity_rise_pct}%</small>` : ""}</strong>
      ${t.quantities.map((n,i) => `<span><small>${esc(r.months[i])}</small> ${esc(n)}${esc(t.unit)}</span>`).join("")}</div>`).join("")}</div></details>`;
}

function entryTitle(e) {
  return e.items[0].name + (e.items.length > 1 ? ` 等 ${e.items.length} 项` : "");
}

export function expenseList(v,{esc,icon}) {
  const filtered = expenseRows(v);
  if (!filtered.length) {
    if (v.report.entries.length) return `<div class="ex-empty">没有符合条件的记录。<button class="ex-link" data-clear>清除筛选</button></div>`;
    return `<div class="ex-empty">${icon("receipt")}<strong>这个月还没有费用记录</strong>
      <span>记下第一笔费用后，就能按分类查看支出并导出月报。</span></div>`;
  }
  const pages = Math.ceil(filtered.length / pageSize);
  const page = Math.min(v.page, pages - 1);
  const rows = filtered.slice(page*pageSize, (page+1)*pageSize);
  return rows.map(e => {
    const item = e.items[0];
    const sub = [e.date, v.team && e.owner, e.merchant, item.spec, item.quantity && item.quantity+item.unit].filter(Boolean).join(" · ");
    const pending = e.status === "pending";
    return `<button class="ex-row is-${e.status}" data-entry="${e.id}">
      <span class="ex-mark">${icon(pending ? "clock" : e.file_id ? "receipt" : "list")}</span>
      <span class="ex-meta"><strong>${esc(entryTitle(e))}</strong><small>${esc(sub)}</small></span>
      <span class="ex-category">${esc(e.category)}</span>
      <span class="ex-amount"><small>${esc(e.currency)}</small> ${e.refund_of?"−":""}${amount(e.total)}</span>
      <span class="ex-status">${statuses[e.status]}</span>${icon("chevron-right")}
      ${pending ? `<span class="ex-question">${esc(e.checks[0].question)}</span>` : ""}
    </button>`;
  }).join("") + (pages>1 ? `<div class="ex-pager">
    <button class="btn" data-page="${page-1}" ${page===0?"disabled":""}>上一页</button>
    <span>${page+1} / ${pages} · ${filtered.length} 笔</span>
    <button class="btn" data-page="${page+1}" ${page+1===pages?"disabled":""}>下一页</button></div>` : "");
}

export function expensePage(v,ui) {
  const {esc,icon} = ui;
  return `<div class="expenses">
    ${monthBar(v,ui)}
    <div class="ex-columns">${totals(v.report,ui)}${compose(v,ui)}</div>
    ${v.report.price_alerts?.length?`<details class="ex-trends" open><summary>${icon("activity")}单价上升 · ${v.report.price_alerts.length} 项 ${icon("chevron-down")}</summary>
       <div>${v.report.price_alerts.map(x=>`<p>${esc(x)}</p>`).join("")}</div></details>`:""}
    ${trendRows(v.report,ui)}
    ${policyRows(v,ui)}
    ${!v.team&&v.report.aliases?.length?`<details class="ex-trends ex-policies"><summary>${icon("checks")}个人品名 · ${v.report.aliases.length} 项${icon("chevron-down")}</summary>
      <p>智能识别会沿用已确认的品名。移除后不再沿用，历史账目保持原样。</p>
      <div>${v.report.aliases.map(a=>`<article>${esc(a.name)} → <strong>${esc(a.canonical)}</strong> · ${esc([a.spec,a.unit,a.currency].filter(Boolean).join(" · "))} <button class="ex-link" data-forget="${a.id}">移除</button></article>`).join("")}</div>
    </details>`:""}
    <section class="ex-register" aria-label="费用记录">
      <div class="ex-filter"><div class="ex-tabs" role="group" aria-label="按状态筛选">
        ${Object.entries({"":"全部",pending:"待核对",posted:"已入账",void:"已作废"}).map(([key,name])=>
          `<button data-status="${key}" aria-pressed="${key===v.status}">${name}</button>`).join("")}</div>
        <label>${icon("search")}<input type="search" placeholder="品名、商家、票号…" maxlength="128" aria-label="搜索本月费用" value="${esc(v.query)}"></label>
      </div>
      <div class="ex-list">${expenseList(v,ui)}</div>
    </section>
  </div>`;
}

export function mountExpenses(el, v, ui) {
  const {api,invoke,signal,reload} = ui;
  if (!v.report) {
    el.innerHTML = '<button class="btn" data-action="refresh">重新读取费用</button>';
    return;
  }
  v.send ||= formTool(invoke);
  el.innerHTML = expensePage(v,ui);
  const page = el.querySelector(".expenses");
  const form = page.querySelector(".ex-compose");
  const message = form.querySelector("[role=status]");
  const error = form.querySelector("[role=alert]");
  const fieldset = form.querySelector("fieldset");
  const input = form.querySelector("input[type=file]");
  const search = page.querySelector("input[type=search]");
  const [year,month] = page.querySelectorAll(".ex-month select");
  const refreshList = () => {
    page.querySelectorAll(".ex-tabs button").forEach(b => b.setAttribute("aria-pressed",b.dataset.status===v.status));
    page.querySelector(".ex-list").innerHTML = expenseList(v,ui);
  };
  const filter = (status,query) => {
    v.status = status;
    v.query = search.value = query;
    v.page = 0;
    refreshList();
  };
  const visit = (date,team) => {
    if (date < "1901-01" || date > v.report.today.slice(0,7) || !/^\d{4}-\d{2}$/.test(date)) return;
    Object.assign(v,{ month:date,team,status:"",query:"",page:0,notice:"" });
    void reload();
  };
  const choose = file => {
    v.file = file;
    const box = form.querySelector(".ex-file");
    box.hidden = !file;
    box.querySelector("span").textContent = file?.name || "";
    error.textContent = message.textContent = v.notice = "";
    input.value = "";
  };
  const fileID = async progress => {
    if (!v.file) return 0;
    if (v.file.id) return v.file.id;
    const [id] = await sendBatch(v.file.batch,api,signal,progress);
    return id;
  };
  const saved = (action, result) => {
    const {id,date,status} = result.data;
    if (action === "record_expense") {
      v.file = null;
      v.text = "";
    }
    v.month = date.slice(0,7);
    v.status = v.query = "";
    v.page = 0;
    v.open = status === "pending" ? id : null;
    v.notice = v.open ? `费用 #${id} 已记录，待核对后计入实付。` : result.result;
    if (!signal.aborted) void reload();
  };
  const uploadProof = async (file,progress) => {
    const [id]=await sendBatch(uploadBatch([file],{limit:1,purpose:"receipt"}),api,signal,progress);
    return id;
  };
  const context = {...ui, amount, saved, statuses, today:v.report.today, policies:v.report.policies||[], fileID, uploadProof, receiptTypes};
  const details = id => {
    const e = v.report.entries.find(row => row.id === id);
    if (e) expenseDetail(e,context);
  };
  const selectFile = file => {
    if (!file) return;
    const ext = file.name.split(".").pop().toLowerCase();
    if (!receiptTypes.split(",").includes("."+ext)) {
      error.textContent = "请选择 PDF、常用图片或纯文本凭据。";
      return;
    }
    choose({ name:file.name, batch:uploadBatch([file],{limit:1, purpose:"receipt"}) });
  };
  input.onchange = () => selectFile(input.files[0]);
  form.ondragover = event => event.preventDefault();
  form.ondrop = event => {
    event.preventDefault();
    if (v.busy) return;
    if (event.dataTransfer.files.length !== 1) error.textContent = "每次只处理一张凭据。";
    else selectFile(event.dataTransfer.files[0]);
  };
  form.querySelector("textarea").oninput = event => {
    v.text = event.target.value;
    message.textContent = v.notice = "";
  };
  form.onsubmit = async event => {
    event.preventDefault();
    if (v.busy) return;
    if (!(v.file || v.text.trim())) {
      error.textContent = "请写下这笔费用，或选择一张票据。";
      form.querySelector("textarea").focus();
      return;
    }
    fieldset.disabled = v.busy = true;
    let complete;
    v.saving = new Promise(resolve => { complete = resolve; });
    page.querySelectorAll(".ex-head :is(button,select)").forEach(el=>{
      if (!el.disabled) {el.disabled=true; el.dataset.busy="";}
    });
    message.textContent = error.textContent = v.notice = "";
    try {
      const file_id = await fileID(s => message.textContent = s);
      signal.throwIfAborted();
      message.textContent = file_id ? "正在识别票据并核对金额…" : "正在整理明细并核对历史记录…";
      const result = await v.send("record_expense",{text:v.text.trim(),...(file_id ? {file_id} : {})});
      v.busy = false;
      saved("record_expense",result);
    } catch (err) {
      message.textContent = "";
      if (!signal.aborted) error.textContent = err.message;
    } finally {
      fieldset.disabled = v.busy = false;
      page.querySelectorAll("[data-busy]").forEach(el=>{ el.disabled=false; delete el.dataset.busy; });
      v.saving = null;
      complete();
    }
  };
  search.oninput = () => filter(v.status,search.value);
  year.onchange = month.onchange = () => {
    const date = year.value+"-"+month.value.padStart(2,"0");
    const current = v.report.today.slice(0,7);
    visit(date>current?current:date,v.team);
  };
  page.onclick = event => {
    const btn = event.target.closest("button");
    if (!btn || btn.disabled || signal.aborted) return;
    const d = btn.dataset;
    if (d.scope && (d.scope==="team") !== v.team) visit(v.month,d.scope==="team");
    if (d.delta) visit(shiftMonth(v.month,Number(d.delta)),v.team);
    if ("reconcile" in d) reconcile(v,context,details);
    if (d.forget) {
      const dialog=openForm("移除个人品名",'<p>仅影响今后的识别结果。</p><p role="alert" class="form-error"></p><button class="btn danger" data-remove-alias>确认移除</button>',signal);
      const remove=dialog.querySelector("[data-remove-alias]");
      remove.onclick=async()=>{
        remove.disabled=true;
        try{
          await api("/api/expenses/aliases/"+d.forget,{method:"DELETE"});
          if(!signal.aborted){dialog.close();void reload();}
        }catch(err){dialog.querySelector("[role=alert]").textContent=err.message;remove.disabled=false;}
      };
    }
    if ("draft" in d) policyDialog(v,ui,null,"draft",d.draft);
    if ("adjust" in d) reviewDialog(v,ui,d.adjust);
    if ("decide" in d) {
      const rule = v.report.policies.find(p=>p.id===Number(d.rule));
      if (rule?.settings && d.decide==="publish") reviewDialog(v,ui,rule.category,rule);
      else policyDialog(v,ui,rule,d.decide);
    }
    if (d.example) {
      if(d.month===v.month)details(Number(d.example));
      else {v.open=Number(d.example);visit(d.month,true);}
    }
    if ("export" in d) void ui.downloadResource(expensePath(v,true),`${v.team?"全公司":"个人"}费用月报-${v.month}.xlsx`,btn);
    if ("upload" in d) input.click();
    if ("library" in d) chooseReceipt(context,choose,receiptTypes);
    if ("remove" in d) choose(null);
    if ("manual" in d) expenseForm(null,context,v.file?.name);
    if (d.entry) details(Number(d.entry));
    if ("clear" in d) filter("","");
    if ("status" in d) {
      const shortcut = btn.classList.contains("ex-pending");
      filter(d.status,shortcut?"":v.query);
      if (shortcut) page.querySelector(".ex-tabs [aria-pressed=true]").focus();
    }
    if (d.page) {
      v.page = Number(d.page);
      refreshList();
      page.querySelector("[data-entry]")?.focus();
    }
  };
  if (v.open) {
    const id = v.open;
    v.open = null;
    details(id);
  }
}

function reconcile(v,ui,details) {
  const {signal,api,esc}=ui;
  const dialog=openForm(`${v.month} · ${v.team?"公司":"个人"}流水对账`,`
    <form><fieldset>
      <p>核对当月已入账记录。文件只在本次请求中比对，不保存流水，不会自动记账。</p>
      <label class="field">选择 CSV 或制表符文件<input class="input" type="file" accept=".csv,.tsv,.txt"></label>
      <label class="field">或粘贴流水表格<textarea class="textarea" name="statement" rows="5" placeholder="日期,金额,币种,商家,方向&#10;${v.month}-01,40.00,CNY,便利店,支出"></textarea></label>
      <p>必填日期、金额和币种。金额用正数，方向默认支出，退款须注明。商家可省略。最多 2,000 行，UTF-8 文件不超过 1 MB。</p>
      <div role="alert" class="form-error"></div>
      <button type="submit" class="btn primary">预览差异</button>
    </fieldset></form><section aria-live="polite" class="ex-compare"></section>`,signal);
  dialog.classList.add("ex-dialog","ex-wide");
  const form=dialog.querySelector("form");
  const text=form.querySelector("textarea"),file=form.querySelector("input");
  const error=form.querySelector("[role=alert]"),out=dialog.querySelector(".ex-compare");
  file.onchange=()=>{text.value="";out.textContent="";};
  text.oninput=()=>{file.value="";out.textContent="";};
  const link=id=>`<button class="ex-link" type="button" data-show="${id}">#${id}</button>`;
  form.onsubmit=async event=>{
    event.preventDefault();
    if (form.querySelector("fieldset").disabled) return;
    formBusy(dialog,true);error.textContent="";out.textContent="";
    try {
      const chosen=file.files[0];
      if (chosen?.size>1048576) throw new Error("文件超过 1 MB，请分月整理。");
      const statement=chosen?new TextDecoder("utf-8",{fatal:true}).decode(await chosen.arrayBuffer()):text.value.trim();
      if (!statement) throw new Error("请选择文件或粘贴流水。");
      const r=await api("/api/expenses/reconcile",{method:"POST",signal,body:JSON.stringify({month:v.month,scope:v.team?"team":"mine",statement})});
      const rows=r.rows.filter(x=>x.status!=="matched");
      const unmatched=r.unmatched||[];
      out.innerHTML=`<strong>${r.rows.length} 条流水 · ${r.matched} 条唯一匹配</strong>
        <p>${r.uncertain} 条待核对，${rows.length-r.uncertain} 条未找到对应费用，${unmatched.length} 笔账内记录未在流水出现。</p>
        ${rows.map(x=>`<p>第 ${x.row} 行 · ${esc(x.date)} ${esc(x.merchant||"")} ${x.refund?"退款":"支出"} ${esc(x.currency)} ${amount(x.amount)}
          ${x.status==="uncertain"?"待核对 "+x.candidates.map(link).join(" "):"未匹配"}</p>`).join("")}
        ${unmatched.length?"<p>仅账内有记录 "+unmatched.map(link).join(" ")+"</p>":""}`;
      out.scrollIntoView({block:"nearest"});
    } catch(err) {error.textContent=err.message;}
    finally {formBusy(dialog,false);}
  };
  out.onclick=event=>{
    const id=Number(event.target.closest("[data-show]")?.dataset.show);
    if(id){dialog.close();details(id);}
  };
}

function policyRows(v,{esc,icon,me}) {
  const proposals=v.team?v.report.policy_suggestions||[]:[];
  const policies=(v.report.policies||[]).filter(p=>v.team||p.status==="active");
  const drafts=policies.filter(p=>p.status==="draft").length;
  if(!policies.length&&!v.team)return "";
  const actions=p=>{
    if(!v.team||!me.is_superadmin)return "";
    const button=(key,label)=>`<button class="ex-link" data-rule="${p.id}" data-decide="${key}">${label}</button>`;
    return p.status==="draft"?button("publish","审核发布")+button("reject","驳回"):button("retire","停用");
  };
  return `<details class="ex-trends ex-policies" ${drafts||proposals.length?"open":""}>
    <summary>${icon("checks")}费用制度 <small>${policies.length-drafts} 条生效中${drafts?" · "+drafts+" 条待审核":""}${proposals.length?" · "+proposals.length+" 项反复核对":""}</small>${icon("chevron-down")}</summary>
    <div>
      ${v.team?'<button class="ex-link" data-draft="">起草费用制度</button><button class="ex-link" data-adjust="">调整核对策略</button>':""}
      ${proposals.map(g=>`<article><strong>${esc(g.item)}</strong> · 近三个月有 ${g.count} 笔相似疑问已说明${g.repeated>1?"，其中 "+g.repeated+" 笔说明相同":""}
        <p>核对依据 ${g.examples.map(x=>`<button class="ex-link" data-example="${x.id}" data-month="${esc(x.month)}">#${x.id}</button>`).join(" ")}
        <button class="ex-link" data-draft="${esc(g.category)}">起草该分类的要求</button>
        <button class="ex-link" data-adjust="${esc(g.category)}">试算该分类</button></p></article>`).join("")}
      ${policies.map(p=>`<article><strong>#${p.id} ${esc(p.category||(p.settings?"通用策略":"全部分类"))}</strong> · ${p.settings?"核对策略":p.require_note?"逐笔说明":"仅供参考"}${p.status==="draft"?" · 待审核":""}
        ${p.proposer?" · "+esc(p.proposer)+" 起草":""}<p>${esc(p.body)}</p>
        ${p.settings && p.body!==reviewSummary(p.settings)?`<p>${esc(reviewSummary(p.settings))}</p>`:""}
        ${v.team&&p.settings&&p.status==="active"?`<button class="ex-link" data-adjust="${esc(p.category)}">调整</button>`:""}${actions(p)}</article>`).join("")}
    </div>
  </details>`;
}

function policyDialog(v,{esc,api,signal,reload},rule,action,category=""){
  const draft=action==="draft";
  if(!v.team||(!draft&&!rule))return;
  const title={draft:"起草费用制度",publish:"审核并发布",reject:"驳回草稿",retire:"停用制度"}[action];
  const dialog=openForm(title,`<form><fieldset>
    ${draft?`<label>适用分类<input class="input" name="category" maxlength="32" value="${esc(category)}" placeholder="留空适用于所有分类"></label>
      <label>制度正文<textarea class="textarea" name="body" maxlength="240" required placeholder="请说明适用情况、需要核对的事实和例外条件"></textarea></label>
      <label><input type="checkbox" name="note"> 需要经办人逐笔说明</label>
      <p>草稿仅供财务复核人和管理员审核。发布后全员可见，请移除个人信息和原始票据内容。</p>`:
      `<strong>#${rule.id} ${esc(rule.category||(rule.settings?"通用策略":"全部分类"))} · ${rule.settings?esc(reviewSummary(rule.settings)):rule.require_note?"逐笔说明":"仅供参考"}</strong>
       <p>${esc(rule.body)}</p>${action==="publish"?'<label><input type="checkbox" required> 我已核实适用范围与内容，确认可向全员公开。</label>':"<p>不会变更已入账记录。</p>"}`}
    <div role="alert" class="form-error"></div>
    <button class="btn primary" type="submit">${draft?"提交审核":title}</button>
  </fieldset></form>`,signal);
  dialog.classList.add("ex-dialog");
  dialog.querySelector("form").onsubmit=async event=>{
    event.preventDefault();
    const f=event.currentTarget.elements;
    formBusy(dialog,true);
    try{
      if(draft)await v.send("propose_expense_policy",{category:f.category.value.trim(),body:f.body.value.trim(),require_note:f.note.checked});
      else await api("/api/expenses/policies/"+rule.id,{method:"POST",body:JSON.stringify({action})});
      if(!signal.aborted){dialog.close();v.notice=draft?"已送审，发布前不生效。":"制度状态已更新。";void reload();}
    }catch(err){dialog.querySelector("[role=alert]").textContent=err.message;formBusy(dialog,false);}
  };
}
