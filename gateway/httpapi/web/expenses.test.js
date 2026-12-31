import test from "node:test";
import assert from "node:assert/strict";
import { newExpenses, expensePage, expensePath, shiftMonth, amount, expenseRows, expenseList, loadExpenses } from "./expenses.js";
import { publishedGuidance, impactView, reviewSummary } from "./expense-review.js";
import { lineSum } from "./expense-forms.js";

const ui = {
  me: { id: 1, is_superadmin: false },
  esc: value => String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll('"', "&quot;"),
  icon: name => `<i>${name}</i>`,
};
function page() {
  const item = { name: "饮用水", unit: "箱", quantity: "4", amount: "80.00", spec: "500ml × 24" };
  const paid = { id: 1, date: "2026-12-24", owner: "小陈", source: "text", status: "posted", category: "茶水",
    currency: "CNY", total: "80.00", items: [item], invoice_no: "00001357911", merchant: "云上商店" };
  const pending = { ...paid, id: 2, invoice_no: "", status: "pending", items: [{...item, name:"可乐"}],
    checks: [{question: "一瓶还是一箱？"}], total: "30.00" };
  const report = { months: ["2026-10","2026-11","2026-12"], entries: [paid,pending], today: "2026-12-29",
    posted: 1, pending: 1, totals: [{currency: "CNY",posted:"80.00",pending:"30.00",categories:{"茶水":"80.00"}}],
    trends: [{name: item.name,spec:item.spec,unit:item.unit,currency:"CNY",quantities:["2","2","4"]}] };
  return {...newExpenses(), month:"2026-12", report};
}

test("period and view scope are explicit, local filters do not silently change the workbook",()=>{
  const v = page();
  assert.equal(shiftMonth("2026-01",-1),"2025-12");
  assert.equal(shiftMonth("2026-12",1),"2027-01");
  assert.equal(expensePath(v),"/api/expenses?scope=mine&month=2026-12");
  v.team=true;
  v.query="饮用水";
  v.status="posted";
  assert.equal(expensePath(v,true),"/api/expenses?scope=team&month=2026-12&format=xlsx");
  assert.doesNotMatch(expensePage(page(),ui),/data-scope="team"/);
  assert.match(expensePage(v,{...ui,me:{is_superadmin:true}}),/data-scope="team" aria-pressed="true"/);
});

test("pending first, with explanations, and filters preserve exact invoice numbers",()=>{
  const v = page();
  assert.deepEqual(expenseRows(v).map(row=>row.id),[2,1]);
  assert.deepEqual(v.report.entries.map(row=>row.id),[1,2]);
  assert.match(expenseList(v,ui),/一瓶还是一箱/);
  v.query="００００１３５７９";
  assert.deepEqual(expenseRows(v).map(row=>row.id),[1]);
  v.status="pending";
  assert.match(expenseList(v,ui),/没有符合条件/);
  v.query="可 乐";
  assert.equal(expenseRows(v).length,1);
  assert.match(expensePage(v,ui),/2026-10.*2箱.*2026-12.*4箱/s);
  v.report.entries=Array.from({length:21},(_,k)=>({...v.report.entries[1],id:k+1}));
  assert.equal(expenseList(v,ui).match(/data-entry=/g).length,20);
  v.page=1;
  assert.equal(expenseList(v,ui).match(/data-entry=/g).length,1);
});

test("receipt and model text are escaped in the register and compose field",()=>{
  const v = page();
  const bad = '"><img src=x onerror="test">';
  v.text=v.query=bad;
  v.file={name:bad};
  v.report.entries[1].items[0].name=bad;
  v.report.entries[1].checks[0].question=bad;
  v.report.trends[0].spec=bad;
  const html=expensePage(v,ui);
  assert.doesNotMatch(html,/<img/);
  assert.match(html,/&lt;img/);
});

test("line amounts add as cents and preserve financial precision",()=>{
  assert.equal(lineSum(["0.10","0.2","0.05"]),"0.35");
  assert.equal(amount("9999999999999.01"),"9,999,999,999,999.01");
  for(const invalid of ["1e2"," -1","12.0001","0.001","1.2元",""]) assert.equal(lineSum([invalid]),"");
});

test("refresh waits for pending writes, aborted views cannot publish their result",async()=>{
  const v=page();
  const controller=new AbortController();
  let release, reads=0;
  v.saving = new Promise(resolve=>{release=resolve});
  const newest = page().report;
  const work=loadExpenses(v,async()=>{reads++;return newest},controller.signal);
  assert.equal(reads,0);
  release();
  await work;
  assert.equal(v.report,newest);
  await loadExpenses(v,async()=>{controller.abort();return newest},controller.signal);
  assert.equal(v.report,null);
});

test("draft policy and rule controls stay scoped to the company review",()=>{
  const v=page();
  v.report.policies=[{id:3,status:"draft",body:"<草稿>"},{id:4,status:"active",body:"活动说明"}];
  const mine=expensePage(v,ui);
  assert.doesNotMatch(mine,/草稿|data-decide/);
  assert.match(mine,/活动说明/);
  v.team=true;
  assert.doesNotMatch(expensePage(v,ui),/data-decide/);
  const team=expensePage(v,{...ui,me:{is_superadmin:true}});
  assert.match(team,/data-decide="publish"/);
  assert.match(team,/&lt;草稿/);
});

test("review scope, numeric settings, trend evidence and impact are clear", () => {
  const v = page(), settings = { price_rise_pct:22, quantity_rise_pct:65, history_months:6, match_days:0 };
  const all = {id:1,category:"",status:"active",settings,body:"一般策略"};
  const special = {id:2,category:"Ａ 茶",status:"active",settings,body:"专项策略"};
  const rules = [all,special,{...all,status:"draft"}];
  assert.deepEqual(publishedGuidance(rules,"a茶"),[special]);
  assert.deepEqual(publishedGuidance(rules,"其他"),[all]);
  assert.match(reviewSummary(settings), /单价 \+22%.*补票限同日/);
  Object.assign(v.report.trends[0],{...settings,prior_peak:"2"});
  v.report.policies=rules;
  const mine = expensePage(v,ui);
  assert.match(mine,/前 6 个月最高 2箱/);
  assert.doesNotMatch(mine,/data-adjust|data-decide/);
  v.team=true;
  assert.match(expensePage(v,ui),/data-adjust="Ａ 茶"/);
  const impact = {price:{alerts:1,comparable:2},quantity:{alerts:0,comparable:2},flagged:1,matched_receipts:1};
  const preview = impactView({month:"<date>",sample:3,pending_receipts:2,baseline:impact,trial:impact,added:0,removed:0,other_changed:1},ui.esc);
  assert.match(preview,/1 笔其他分类/);
  assert.doesNotMatch(preview,/<date>|undefined|NaN/);
});
