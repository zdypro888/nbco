"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");

const ui = {
  esc: x => String(x ?? "").replaceAll("&", "&amp;").replaceAll("<","&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;"),
  fmtTime: () => "10:20",
};

const method = { version: 1, summary: "复核账单", trigger: "账单、对账", procedure: "汇总明细", constraints: "仅检查当期" };
const active = {
  id: 2, revision: 5, status: "compare", task_kind: "general", task_id: 5, project: "业务组",
  title: "对账", worker: "报表助手", reviewer: "经理", current: { version: 3, mode: "compare", content: method },
};

test("practice stats show actual denominators and only measured usage", async () => {
  const { practiceMetrics } = await import("./learning.js");
  const result = practiceMetrics({ ...active.current, stats: [
    { arm: "treatment", assigned: 8, delivered: 6, reported: 3, used: 1, used_reviewed: 1, used_accepted: 0, accepted: 2, rejected: 2, token_samples: 2, tokens: 300 },
  ] });
  for (const label of ["50% · 2/4", "自报采纳 1/3", "采纳后首次通过 0/1", "150 tokens", "2 个样本", "外部 CLI 用量不完整", "未下发组", "暂无验收", "暂无用量样本"]) {
    assert.ok(result.includes(label), label);
  }
  assert.doesNotMatch(result, /NaN|undefined|0% · 0\/0|提升/);
});

test("coverage separates missing feedback, unsuccessful delivery, and control tasks", async () => {
  const { practiceMetrics, practicePanel } = await import("./learning.js");
  const current = { ...active.current, stats: [
    { arm: "treatment", assigned: 11, delivered: 4, reported: 2, used: 0, accepted: 1, rejected: 1,
      failed: 1, claimed: 1, retry_wait: 1, awaiting_input: 1, cancelled: 1, released: 1, expired: 1, reclaimed: 3 },
    { arm: "control", assigned: 6, delivered: 6, reported: 0, used: 0, accepted: 2, rejected: 0 },
  ] };
  const result = practiceMetrics(current);
  for (const label of ["50% · 1/2", "100% · 2/2", "2 项无人工验收记录", "4 项无人工验收记录",
    "执行失败 1", "等待重试 1", "已领取 1", "等待处理 1", "已取消 1", "领取已释放 1", "领取已过期 1",
    "3 项曾重新领取", "自报采纳 0/2 · 2 项未报告", "本组不下发这条经验"]) {
    assert.ok(result.includes(label), label);
  }
  assert.doesNotMatch(result, /6 项未报告|NaN|undefined|提升/);
  const list = practicePanel({ items: [{ ...active, current }] }, ui);
  assert.match(list, /role="group" aria-label="经验状态"/);
  assert.match(list, /交付 4\/11 · 首次通过 50% · 1\/2/);
  assert.match(list, /交付 6\/6 · 首次通过 100% · 2\/2/);
});

test("a preview shows gained and lost matches, unused terms and no unescaped history", async () => {
  const { practicePreview, practiceEditor } = await import("./learning.js");
  const terms = ["渠道", "退款", "<em>"];
  const samples = [
    { task_id: 5, title: "普通采购", matches: [], previous: false },
    { task_id: 4, title: "旧月报", matches: [], previous: true },
    { task_id: 3, title: "渠道月报", matches: ["渠道"], previous: true },
    { task_id: 2, title: "<em>核对", matches: ["退款"], previous: false },
  ];
  const html = practicePreview({ version: 3, terms, samples }, ui.esc);
  for (const label of ["命中 2/4", "与 v3", "新增命中 1 项", "不再命中 1 项", "未命中的短语 · &lt;em&gt;",
    "普通采购", "旧月报", "命中短语 · 渠道", "&lt;em&gt;核对"]) {
    assert.ok(html.includes(label), label);
  }
  assert.doesNotMatch(html, /<em>|提升|通过率/);
  const draft = practicePreview({ version: 0, terms, samples }, ui.esc);
  assert.doesNotMatch(draft, /新增命中|不再命中|与 v0/);
  assert.match(practicePreview({ version: 0, terms, samples: [] }, ui.esc), /还没有/);
  assert.match(practiceEditor(active, ui), /type="button" data-preview/);
  assert.doesNotMatch(practiceEditor({ ...active, status: "merged" }, ui), /data-preview/);
});

test("practice operations pin the observed revision and restore only a published version", async () => {
  const { practiceDecision, practiceEditor } = await import("./learning.js");
  const values = new Map(Object.entries({ ...method, mode: "active", note: " 检查 " }));
  const publish = practiceDecision(active, "publish", values);
  assert.deepEqual(publish, { action: "publish", revision: 5, mode: "active", content: method, note: "检查" });
  const html = practiceEditor({ ...active, history: [{ version: 1, mode: "active", content: method }, { version: 0, content: method }] }, ui);
  assert.match(html, /选择 v1 恢复/);
  assert.doesNotMatch(html, /选择 v0 恢复|驳回草稿/);
  values.set("procedure", "   ");
  assert.throws(() => practiceDecision(active, "publish", values), /步骤/);
  assert.deepEqual(practiceDecision(active, "publish", values, 1),
    { action: "restore", revision: 5, restore: 1, mode: "active", note: "检查" });
  assert.deepEqual(practiceDecision(active, "pause", values), { action: "pause", revision: 5, note: "检查" });
});

test("untrusted proposals and task evidence are escaped across list and editor", async () => {
  const { practiceEditor, practicePanel, candidateEditor, candidateRows } = await import("./learning.js");
  const payload = '"></textarea><div>unexpected</div>';
  const content = { ...method, procedure: payload, trigger: payload, summary: payload };
  const item = { ...active, title: payload, feedback: payload, current: { ...active.current, content } };
  const c = { ID: 2, Title: payload, Kind: "skill", Content: JSON.stringify(content), Evidence: { value: payload } };
  for (const html of [practiceEditor(item, ui), practicePanel({ items: [item] }, ui), candidateEditor(c, ui), candidateRows([c], ui)]) {
    assert.doesNotMatch(html, /<div>unexpected/);
    assert.match(html, /&lt;div&gt;unexpected/);
  }
});

test("knowledge approval requires a supported, durable pending asset", async () => {
  const { candidateEditor, practicePath } = await import("./learning.js");
  const candidate = { Kind: "knowledge", Content: "正文", MemoryClass: "unclassified", Status: "pending" };
  assert.doesNotMatch(candidateEditor(candidate, ui), /批准发布/);
  assert.match(candidateEditor(candidate, ui), /标记为长期有效/);
  candidate.MemoryClass = "durable";
  assert.match(candidateEditor(candidate, ui), /批准发布/);
  for (const Kind of ["script", "profile", "skill", "summary"]) {
    assert.doesNotMatch(candidateEditor({ ...candidate, Kind }, ui), /批准发布/);
  }
  assert.equal(practicePath({ status: "paused", offset: 20 }), "/api/admin/practices?status=paused&offset=20");
  assert.equal(practicePath({ status: "wrong", offset: -1 }), "/api/admin/practices");
});

test("a revision submits both observed revisions and keeps merged drafts read only", async () => {
  const { practiceDecision, practiceEditor, practicePath } = await import("./learning.js");
  const item = { ...active, id: 8, status: "pending", revision: 1,
    base: { id: active.id, version: 3, used_version: 1, revision: active.revision, content: method, mode: "compare" },
    current: { version: 0, mode: "pending", content: method } };
  assert.match(practiceEditor(item, ui), /自报采用了 v1[\s\S]*基于 v3 改进/);
  const values = new Map(Object.entries({ ...method, mode: "compare" }));
  assert.deepEqual(practiceDecision(item, "publish", values, 0, true),
    { action: "revise", base_id: 2, base_revision: 5, revision: 1, mode: "compare", content: method, note: "" });
  assert.equal(practiceDecision(item, "publish", values, 0, false).action, "publish");
  values.set("procedure", "检".repeat(1401));
  assert.throws(() => practiceDecision(item, "publish", values, 0, true), /1400/);
  values.set("procedure", "请移除 [redacted]");
  assert.throws(() => practiceDecision(item, "publish", values), /脱敏/);
  assert.deepEqual(practiceDecision(item, "reject", values, 0, true), { action: "reject", revision: 1, note: "" });
  const merged = practiceEditor({ ...item, status: "merged", merged_into: 2, merged_version: 4 }, ui);
  assert.match(merged, /已合入经验 #2 的 v4/);
  assert.doesNotMatch(merged, /<form|发布|改进/);
  assert.equal(practicePath({ status: "merged" }), "/api/admin/practices?status=merged");
});

test("AI editing sends only the visible method and can shorten long merged steps", async () => {
  const { practiceDraft, practiceEditor } = await import("./learning.js");
  const longMethod = { ...method, procedure: "验证".repeat(1200) };
  const values = new Map(Object.entries({ ...longMethod, mode: "active", note: "私有备注", history: "其他数据" }));
  assert.deepEqual(practiceDraft(active, values), { revision: 5, content: longMethod });
  const editor = practiceEditor(active, ui);
  assert.match(editor, /让 AI 整理步骤/);
  assert.match(editor, /上面四项发送给当前配置的模型/);
  assert.doesNotMatch(practiceEditor({ ...active, status: "merged" }, ui), /data-suggest/);
  values.set("procedure", "先检查 [redacted]");
  assert.throws(() => practiceDraft(active, values), /脱敏/);
});

test("semantic matching is a reviewed version setting, separate from history preview and adoption", async () => {
  const { practiceEditor, practiceDecision, practicePanel } = await import("./learning.js");
  const values = new Map(Object.entries({ ...method, mode: "compare", matching: "semantic" }));
  const optedIn = { ...active, current: { ...active.current, semantic_match: true } };
  assert.match(practiceEditor(optedIn, ui), /value="semantic" selected/);
  assert.doesNotMatch(practiceEditor(active, ui), /value="semantic" selected/);
  assert.match(practicePanel({ items: [optedIn] }, ui), /AI 语义匹配/);
  assert.match(practiceEditor(optedIn, ui), /只代表字面匹配/);
  assert.equal(practiceDecision(active, "publish", values).semantic_match, true);
  assert.equal(practiceDecision(active, "publish", values, 1).semantic_match, undefined);
  assert.equal(practiceDecision(active, "pause", values).semantic_match, undefined);
  values.set("matching", "literal");
  assert.equal(practiceDecision(optedIn, "publish", values).semantic_match, undefined);
});

test("only durable global script candidates offer the draft and test path", async () => {
  const { candidateEditor } = await import("./learning.js");
  const candidate = { ID: 22, Scope: "global", Status: "pending", Kind: "script", MemoryClass: "durable", Content: "example" };
  const html = candidateEditor(candidate, ui);
  assert.match(html, /核对脚本候选 #22.*停用.*测试.*按版本确认/);
  assert.doesNotMatch(html, /批准发布|value="approve"/);
  assert.doesNotMatch(candidateEditor({ ...candidate, Scope: "worker" }, ui), /核对脚本候选|value="approve"/);
});
