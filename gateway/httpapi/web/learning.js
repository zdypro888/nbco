import { formBusy, formTool, openForm } from "./team.js";

const labels = new Map([
  ["", "全部"], ["pending", "待审核"], ["active", "已启用"], ["compare", "对照中"], ["paused", "已暂停"], ["merged", "已合入"], ["rejected", "已驳回"],
]);
const taskKinds = new Map([
  ["general", "通用"], ["engineering", "工程"], ["research", "调研"], ["review", "评审"],
  ["operations", "运营"], ["product_design", "产品设计"], ["materials", "资料整理"],
]);
const arms = { control: "未下发组", treatment: "下发组", direct: "直接下发" };
const root = "/api/admin/practices";

export function learningTabs(current) {
  return `<nav class="surface section board-filters learning-tabs" aria-label="学习与评测">
    ${[["practices", "项目经验"], ["candidates", "知识审核"], ["evals", "模型评测"]].map(([key, text]) =>
      `<button type="button" data-learning-tab="${key}" aria-pressed="${current === key}">${text}</button>`).join("")}
  </nav>`;
}

export function practicePath({ status = "", offset = 0 } = {}) {
  const query = new URLSearchParams();
  if (status && labels.has(status)) query.set("status", status);
  if (Number.isSafeInteger(offset) && offset > 0) query.set("offset", offset);
  return query.size ? root + "?" + query : root;
}

function badge(status) {
  const color = { pending: "amber", active: "green", compare: "blue", rejected: "red" }[status] || "";
  return `<span class="pill ${color}">${labels.get(status) || "未知"}</span>`;
}

export function firstPass(row) {
  const count = row.accepted + row.rejected;
  return count ? `${Math.round(100 * row.accepted / count)}% · ${row.accepted}/${count}` : "暂无验收";
}

function armStats(version) {
  const keys = version.mode === "compare" ? ["treatment", "control"] : ["direct"];
  return keys.map(arm => version.stats?.find(row => row.arm === arm) ||
    { arm, assigned: 0, delivered: 0, reported: 0, used: 0, accepted: 0, rejected: 0, token_samples: 0, tokens: 0 });
}

function scopeLabel(p) {
  const topic = p.scope_key && p.scope_key !== `project:${p.project_id}` ? p.scope_key : "";
  return [p.project, topic, taskKinds.get(p.task_kind) || p.task_kind].filter(Boolean).join(" · ");
}

function matchLabel(version) {
  return version.semantic_match ? "AI 语义匹配" : "短语匹配";
}

function practiceRow(p, { esc, fmtTime }) {
  const v = p.current;
  const pending = p.status === "pending";
  const sub = v.version ? `v${v.version} · ${esc(v.content.trigger)}` : (p.feedback ? "返工后通过验收" : "工作机提交了经验");
  const metrics = v.version ? armStats(v).map(r =>
    `<span>${arms[r.arm]} · ${r.assigned ? `交付 ${r.delivered}/${r.assigned} · ` : ""}${r.accepted + r.rejected ? "首次通过 " : ""}${firstPass(r)}</span>`).join("") : "";
  return `<article class="learning-row">
    <div class="learning-copy">
      <div class="learning-meta">${badge(p.status)}<span>#${p.id} · ${esc(scopeLabel(p))}</span>
        <time>${fmtTime(p.updated_at)}</time></div>
      <h3>${esc(v.content.summary)}</h3>
      <div class="subline">${esc(p.worker)} · ${sub}${v.version ? " · " + matchLabel(v) : ""}</div>
      ${metrics ? `<div class="learning-counts">${metrics}</div>` : ""}
    </div>
    <button class="btn ${pending ? "primary" : ""}" type="button" data-practice="${p.id}">${pending ? "审核经验" : v.version ? "查看与调整" : "查看记录"}</button>
  </article>`;
}

export function practicePanel(page, ui) {
  const { status = "", items = [], offset = 0, more } = page;
  const filters = [...labels].map(([key, text]) =>
    `<button data-practice-status="${key}" aria-pressed="${status === key}">${text}</button>`).join("");
  const blank = status || offset ? "当前筛选下没有经验。" :
    "工作机提交项目任务后，若附有新方法或收到过正式退回意见，人工验收通过后会在这里生成草稿。";
  return `<section class="surface section practice-list">
    <div class="section-head"><h2>项目经验</h2><span class="spacer"></span>
      <button class="btn subtle" data-practice-offset="${offset}">刷新列表</button></div>
    <div class="board-filters practice-filters" role="group" aria-label="经验状态">${filters}</div>
    ${items.length ? items.map(p => practiceRow(p, ui)).join("") : `<div class="learning-empty">
      <strong>${status || offset ? "没有匹配的经验" : "从一次验收开始"}</strong>
      <p>${blank}</p>
      ${status || offset ? '<button class="btn" data-practice-status="">查看全部</button>' :
        '<button class="btn" data-route="tasks">查看任务</button>'}
    </div>`}
    ${more || offset ? `<div class="practice-pager">
      <button class="btn" data-practice-offset="${Math.max(0, offset - 20)}" ${offset ? "" : "disabled"}>上一页</button>
      <span>第 ${Math.floor(offset / 20) + 1} 页</span>
      <button class="btn" data-practice-offset="${offset + items.length}" ${more ? "" : "disabled"}>下一页</button>
    </div>` : ""}
  </section>`;
}

function practiceCoverage(r) {
  const reviewed = r.accepted + r.rejected;
  const missing = r.delivered - reviewed;
  const unreported = r.delivered - r.reported;
  const states = [
    ["failed", "执行失败"], ["claimed", "已领取"], ["retry_wait", "等待重试"],
    ["awaiting_input", "等待处理"], ["cancelled", "已取消"], ["released", "领取已释放"], ["expired", "领取已过期"],
  ].filter(([key]) => r[key] > 0).map(([key, label]) => `${label} ${r[key]}`);
  return `<span>${r.delivered} 项已交付 · ${r.rejected} 项退回</span>
    ${missing > 0 ? `<span>已交付中有 ${missing} 项无人工验收记录</span>` : ""}
    ${states.length ? `<span>未交付 · ${states.join("、")}</span>` : ""}
    ${r.reclaimed ? `<span>${r.reclaimed} 项曾重新领取</span>` : ""}
    ${r.arm === "control" ? "<span>本组不下发这条经验</span>" :
      `<span>${r.reported ? `自报采纳 ${r.used}/${r.reported}` : "尚无采纳报告"}${unreported > 0 ? ` · ${unreported} 项未报告` : ""}</span>`}`;
}

export function practiceMetrics(v) {
  if (!v.version) return "";
  const rows = armStats(v);
  const compare = v.mode === "compare";
  const sampleNote = compare && rows.some(r => !r.accepted && !r.rejected) ? "两组都有人工验收后才能比较。" :
    (compare ? "请先核对两组的验收覆盖情况，样本少时通过率波动较大。" : "通过率只看首次人工验收。");
  return `<section class="practice-results">
    <strong>v${v.version} 的首次验收 · ${matchLabel(v)}</strong>
    <div class="practice-arms">
      ${rows.map(r => `<div>
        <span>${arms[r.arm]} · ${r.assigned} 项匹配</span><b>${firstPass(r)}</b>
        ${practiceCoverage(r)}
        ${r.used_reviewed ? `<span>采纳后首次通过 ${r.used_accepted}/${r.used_reviewed}</span>` : ""}
        <span>${r.token_samples ?
          `平均 ${Math.round(r.tokens / r.token_samples).toLocaleString("zh-CN")} tokens · ${r.token_samples} 个样本` : "暂无用量样本"}</span>
      </div>`).join("")}
    </div>
    <small>${sampleNote} 每项任务只统计最后一次匹配的领取记录。采纳由成功交付的工作机自报。平均用量只统计已验收且有用量记录的内置工作机，包含执行和评估。外部 CLI 用量不完整，不计入平均值。</small>
  </section>`;
}

function methodHTML(method, esc) {
  return `<dl class="practice-method">
    ${[["trigger", "触发短语"], ["summary", "摘要"], ["procedure", "操作步骤"], ["constraints", "使用限制"]]
      .map(([key, label]) => `<dt>${label}</dt><dd>${esc(method[key] || "未填写")}</dd>`).join("")}
  </dl>`;
}

function practiceHistory(item, { esc, fmtTime }) {
  const reviewList = (item.reviews || []).map(r => `<li>
    <b>${esc(r.title)}</b><span class="subline"> v${r.version} · ${arms[r.arm]} · ${r.outcome === "accepted" ? "通过" : "退回"} · ${fmtTime(r.created_at)}</span>
    ${r.arm === "control" ? "" : `<span class="subline">${r.used == null ? "未报告采纳情况" : r.used ? "自报已采纳" : "自报未采纳"}</span>`}
    ${r.feedback ? `<p>${esc(r.feedback)}</p>` : ""}
  </li>`).join("");
  const versions = (item.history || []).map(v => `<details>
    <summary>${v.version ? `v${v.version} · ${labels.get(v.mode)}` : "原始草稿"} · ${esc(v.author)} · ${fmtTime(v.created_at)}</summary>
    ${versionSource(v)}
    ${v.note ? `<p>${esc(v.note)}</p>` : ""}
    ${methodHTML(v.content, esc)}
    ${practiceMetrics(v)}
    ${v.version ? `<button class="btn" type="button" data-restore="${v.version}">选择 v${v.version} 恢复</button>` : ""}
  </details>`).join("");
  return `${reviewList ? `<details><summary>近期验收意见（${item.reviews.length}）</summary>
    <ul class="practice-reviews">${reviewList}</ul></details>` : ""}
    ${versions ? `<details><summary>历史版本与原始草稿</summary>${versions}</details>` : ""}`;
}

function versionSource(v) {
  if (v.source_draft_id) return `<p>合入返工草稿 #${v.source_draft_id}</p>`;
  if (v.restored_from) return `<p>从 v${v.restored_from} 恢复</p>`;
  return "";
}

export function practiceEditor(p, ui) {
  const { esc, fmtTime } = ui;
  const v = p.current;
  const c = v.content;
  const origin = `<div class="practice-source">
    <div class="learning-meta">${badge(p.status)}<strong>#${p.id} · ${esc(scopeLabel(p))}</strong></div>
    <p>来源任务 #${p.task_id} · ${esc(p.title)}</p>
    <span>${esc(p.worker)} 交付 · ${esc(p.reviewer)} 于 ${fmtTime(p.accepted_at)} 验收通过</span>
    ${p.feedback ? `<p><strong>此前退回原因</strong> · ${esc(p.feedback)}</p>` : ""}
    ${p.updated_by ? `<p>最近审核人 ${esc(p.updated_by)} · ${fmtTime(p.updated_at)}${p.note ? " · " + esc(p.note) : ""}</p>` : ""}
    ${versionSource(v)}
    ${p.merged_into ? `<p>已合入经验 #${p.merged_into} 的 v${p.merged_version}</p>` : ""}
  </div>`;
  if (p.status === "rejected" || p.status === "merged") return origin + methodHTML(c, esc);
  const next = v.version + 1;
  const b = p.base;
  return `<form autocomplete="off"><fieldset>
    ${origin}
    ${practiceMetrics(v)}
    ${practiceHistory(p, ui)}
    ${b ? `<section class="practice-revision">
      <strong>可改进经验 #${b.id} · ${esc(b.content.summary)}</strong>
      <p>首次交付时工作机自报采用了 v${b.used_version}，随后被退回。你可以合并修正，也可以单独发布这份草稿。</p>
      <details><summary>查看当前 v${b.version}</summary>${methodHTML(b.content, esc)}</details>
      <button type="button" class="btn" data-revise aria-pressed="false">基于 v${b.version} 改进</button>
    </section>` : ""}
    <div class="practice-edits">
      <h3>${v.version ? `编辑下一版 · v${next}` : "核对可复用的步骤"}</h3>
      <p class="form-hint">请删去人员、客户、凭据和单次任务的私有内容。启用后，同一项目和工作主题下，执行同类任务的其他工作机也可收到以下内容。</p>
      <label class="field">摘要<input class="input" name="summary" required maxlength="160" value="${esc(c.summary)}"></label>
      <label class="field">触发短语<input class="input" name="trigger" required maxlength="120" value="${esc(c.trigger)}"
        placeholder="例如月度对账、对账月报"></label>
      <span class="form-hint">用顿号分隔 1 至 8 个短语，每个至少两个字或数字。</span>
      <label class="field">匹配方式
        <select class="select" name="matching">
          <option value="literal">短语匹配 · 任务中出现任一短语</option>
          <option value="semantic" ${v.semantic_match ? "selected" : ""}>AI 语义匹配 · 根据目标和使用限制判断</option>
        </select>
      </label>
      <p class="form-hint">短语版优先。选择 AI 后，没有短语版命中时，当前模型可根据本次任务的标题、目标、说明、验收要求和候选经验的摘要、短语、限制判断是否适用，可能产生用量。换个说法也能匹配，不适用时跳过。</p>
      <div class="practice-preview">
        <button class="btn" type="button" data-preview>试匹配历史任务</button>
        <span class="form-hint">只查本地的短语命中情况，不调用模型或执行任务。结果只代表字面匹配。</span>
        <div role="status" aria-live="polite"></div>
      </div>
      <label class="field">操作步骤<textarea class="textarea" name="procedure" required maxlength="1400" rows="5">${esc(c.procedure)}</textarea></label>
      <label class="field">使用限制（选填）<textarea class="textarea" name="constraints" maxlength="400" rows="2">${esc(c.constraints)}</textarea></label>
      <div class="practice-suggest">
        <button class="btn" type="button" data-suggest>让 AI 整理步骤</button>
        <p class="form-hint">点击后将上面四项发送给当前配置的模型，可能产生用量。请先删除私有信息。建议只供预览。</p>
        <div role="status" aria-live="polite"></div>
      </div>
    </div>
    <div class="practice-restoring" hidden></div>
    <label class="field">应用方式
      <select class="select" name="mode">
        <option value="active">匹配时下发</option>
        <option value="compare" ${v.mode === "compare" ? "selected" : ""}>随机对照，约一半任务下发</option>
      </select>
    </label>
    <p class="form-hint">每项任务最多下发一条项目经验。对照组照常执行，同一任务不会额外运行。</p>
    <label class="field">审核备注（选填）<input class="input" name="note" maxlength="400" placeholder="说明这次变更的原因"></label>
    <div class="form-error" role="alert"></div>
    <div class="inline-actions">
      <button class="btn primary" type="submit" value="publish">${v.version ? `发布 v${next}` : "审核并发布"}</button>
      ${p.status === "pending" ? '<button class="btn danger" type="submit" value="reject" formnovalidate>驳回草稿</button>' :
        p.status === "paused" ? "" : '<button class="btn" type="submit" value="pause" formnovalidate>暂停下发</button>'}
    </div>
  </fieldset></form>`;
}

export function practiceDraft(item, values) {
  const read = key => String(values.get(key) ?? "").trim();
  const content = { version: 1, summary: read("summary"), trigger: read("trigger"), procedure: read("procedure"), constraints: read("constraints") };
  if (!content.summary || !content.trigger || !content.procedure) throw new Error("请填写摘要、触发短语和操作步骤。");
  if (Object.values(content).some(s => String(s).includes("[redacted]"))) throw new Error("请改写含 [redacted] 的内容，避免发布脱敏占位符。");
  return { revision: item.revision, content };
}

export function practiceDecision(item, action, values, restore, revise = false) {
  const read = key => String(values.get(key) ?? "").trim();
  const data = { action, revision: item.revision, note: read("note") };
  if (action === "reject" || action === "pause") return data;
  data.mode = read("mode");
  if (restore) return { ...data, action: "restore", restore };
  if (read("matching") === "semantic") data.semantic_match = true;
  data.content = practiceDraft(item, values).content;
  if ([...data.content.procedure].length > 1400) throw new Error("请把合并后的操作步骤精简到 1400 字以内。");
  if (revise) return { ...data, action: "revise", base_id: item.base.id, base_revision: item.base.revision };
  return data;
}

export function practicePreview({ version, terms, samples }, esc) {
  if (!samples.length) return "除来源任务外，当前范围还没有可供试匹配的执行记录。";
  const hits = samples.filter(s => s.matches.length);
  const misses = samples.filter(s => !s.matches.length);
  const added = hits.filter(s => !s.previous).length;
  const removed = misses.filter(s => s.previous).length;
  const unused = terms.filter(term => !hits.some(s => s.matches.includes(term)));
  const list = (title, rows) => rows.length ? `<details><summary>${title} · ${rows.length} 项</summary>
    <ul class="practice-reviews">${rows.map(s => {
      const change = version && Boolean(s.matches.length) !== s.previous ? (s.previous ? "不再命中" : "新增命中") : "";
      return `<li>${change ? `<b>${change} · </b>` : ""}#${s.task_id} ${esc(s.title)}
        ${s.matches.length ? `<span class="subline">命中短语 · ${esc(s.matches.join("、"))}</span>` : ""}</li>`;
    }).join("")}</ul></details>` : "";
  return `<strong>命中 ${hits.length}/${samples.length} 项任务</strong>
    ${version ? `<p>与 v${version} 的短语相比，新增命中 ${added} 项，不再命中 ${removed} 项。</p>` : ""}
    ${unused.length ? `<p>未命中的短语 · ${esc(unused.join("、"))}</p>` : ""}
    ${list("查看命中", hits)}${list("查看未命中", misses)}
    <p class="form-hint">抽取同项目、同主题、同类型最近 20 项有执行结果的任务，排除来源任务。每项只查首次执行结果对应的输入。实际下发还受优先级、版本状态和随机分组影响。</p>`;
}

function bindPracticePreview(dialog, form, item, getBase, api, esc) {
  const button = form.querySelector("[data-preview]");
  const status = form.querySelector(".practice-preview [role=status]");
  const input = form.elements.trigger;
  let pending;
  function clear() {
    pending?.abort();
    pending = null;
    button.disabled = false;
    status.textContent = "";
  }
  input.addEventListener("input", clear);
  dialog.addEventListener("close", clear, { once: true });
  button.onclick = async () => {
    clear();
    const trigger = input.value.trim();
    if (!trigger) {
      status.textContent = "请先填写触发短语。";
      input.focus();
      return;
    }
    const base = getBase();
    const body = { revision: item.revision, trigger };
    if (base) Object.assign(body, { base_id: base.id, base_revision: base.revision });
    const request = new AbortController();
    pending = request;
    button.disabled = true;
    status.textContent = "正在核对历史任务…";
    try {
      const result = await api(root + "/" + item.id + "/preview", {
        method: "POST", body: JSON.stringify(body), signal: request.signal,
      });
      if (pending === request && dialog.open) status.innerHTML = practicePreview(result, esc);
    } catch (err) {
      if (pending === request && dialog.open) status.textContent = err.message;
    } finally {
      if (pending === request) {
        button.disabled = false;
        pending = null;
      }
    }
  };
  return clear;
}

function bindPracticeSuggestion(dialog, form, item, api, esc, clearPreview) {
  const panel = form.querySelector(".practice-suggest");
  const status = panel.querySelector("[role=status]");
  const ask = panel.querySelector("[data-suggest]");
  const save = form.querySelector('[value="publish"]');
  const fields = ["trigger", "summary", "procedure", "constraints"];
  let controller, suggestion, before;
  function clear() {
    controller?.abort();
    controller = suggestion = before = null;
    ask.disabled = save.disabled = false;
    status.textContent = "";
  }
  function fill(content) {
    clearPreview();
    for (const key of fields) form.elements[key].value = content[key] || "";
  }
  // A stale suggestion must never replace edits made while it was loading.
  form.addEventListener("input", event => {
    if (fields.includes(event.target.name)) clear();
  });
  dialog.addEventListener("close", clear, { once: true });
  panel.onclick = async event => {
    const button = event.target.closest("button");
    if (!button) return;
    if (button.hasAttribute("data-apply") && suggestion) {
      fill(suggestion);
      suggestion = null;
      save.disabled = ask.disabled = false;
      status.innerHTML = '<p>建议已填入，请核对后再发布。</p><button class="btn" type="button" data-undo>撤销填入</button>';
      return;
    }
    if (button !== ask) {
      if (button.hasAttribute("data-undo") && before) fill(before);
      clear();
      return;
    }
    clear();
    const request = new AbortController();
    controller = request;
    try {
      const draft = practiceDraft(item, new FormData(form));
      before = Object.fromEntries(fields.map(key => [key, form.elements[key].value]));
      ask.disabled = save.disabled = true;
      status.innerHTML = '<p>正在整理步骤…</p><button class="btn" type="button">取消整理</button>';
      const result = await api(root + "/" + item.id + "/suggest", {
        method: "POST", body: JSON.stringify(draft), signal: request.signal, timeoutMs: 65000,
      });
      if (request.signal.aborted || !dialog.open) return;
      suggestion = result;
      status.innerHTML = `<h3>建议预览 · 尚未填入</h3>${methodHTML(result, esc)}
        <div class="inline-actions"><button class="btn" type="button">保留原稿</button>
        <button class="btn primary" type="button" data-apply>填入表单</button></div>`;
      status.scrollIntoView({ block: "nearest" });
    } catch (err) {
      if (request.signal.aborted || !dialog.open) return;
      clear();
      status.textContent = err.message;
    }
  };
  return clear;
}

export async function openPractice(id, { api, signal, done, ...ui }) {
  if (!Number.isSafeInteger(id) || id < 1) return;
  const dialog = openForm("项目经验", '<div role="status">正在读取版本与验收记录…</div>', signal);
  dialog.classList.add("practice-dialog");
  const body = dialog.querySelector(".dialog-body");
  let p;
  try {
    p = await api(root + "/" + id, { signal });
    if (!dialog.open || signal.aborted) return;
    if (p.id !== id) throw new Error("经验记录已变化，请刷新后核对。");
    body.innerHTML = practiceEditor(p, ui);
  } catch (err) {
    if (dialog.open && !signal.aborted) body.textContent = err.message;
    return;
  }
  const form = body.querySelector("form");
  if (!form) return;
  const edit = form.querySelector(".practice-edits");
  const preview = form.querySelector(".practice-restoring");
  const save = form.querySelector('[value="publish"]');
  const original = save.textContent;
  const feedback = form.querySelector("[role=alert]");
  let restore = 0;
  let revise = false;
  const clearPreview = bindPracticePreview(dialog, form, p, () => revise && p.base, api, ui.esc);
  const clearSuggestion = bindPracticeSuggestion(dialog, form, p, api, ui.esc, clearPreview);
  const drafts = new Map();
  form.onclick = event => {
    const toggle = event.target.closest("[data-revise]");
    if (toggle && p.base) {
      clearPreview();
      clearSuggestion();
      const b = p.base;
      const fields = ["summary", "trigger", "procedure", "constraints", "mode", "note", "matching"];
      const before = Object.fromEntries(fields.map(key => [key, form.elements[key].value]));
      drafts.set(revise, before);
      revise = !revise;
      const next = drafts.get(revise) || { ...before, ...b.content, mode: b.mode, matching: b.semantic_match ? "semantic" : "literal",
        procedure: [b.content.procedure, before.procedure].filter(Boolean).join("\n\n") };
      for (const key of fields) form.elements[key].value = next[key] || "";
      toggle.setAttribute("aria-pressed", String(revise));
      toggle.textContent = revise ? "切回独立草稿" : `基于 v${b.version} 改进`;
      edit.querySelector("h3").textContent = revise ? `改进经验 #${b.id} · 请整合新旧步骤` : "核对可复用的步骤";
      save.textContent = revise ? `合入经验 #${b.id} 并发布 v${b.version + 1}` : original;
      feedback.textContent = [...next.procedure].length > 1400 ? "合并后已超出 1400 字，请精简操作步骤。" : "";
      return;
    }
    const btn = event.target.closest("[data-restore]");
    if (!btn) return;
    clearPreview();
    clearSuggestion();
    const choice = p.history.find(v => v.version > 0 && v.version === Number(btn.dataset.restore));
    restore = choice?.version || 0;
    edit.hidden = Boolean(restore);
    for (const field of edit.querySelectorAll("input,textarea,select")) field.disabled = Boolean(restore);
    preview.hidden = !restore;
    preview.innerHTML = choice ? `<strong>恢复 v${restore} 的内容和${matchLabel(choice)}，保留已有版本和统计</strong>
      ${choice.semantic_match ? '<p class="form-hint">恢复后可由当前模型比较任务要求和候选经验的摘要、短语、限制，可能产生用量。</p>' : ""}
      ${methodHTML(choice.content, ui.esc)}<button type="button" class="btn" data-restore="0">取消恢复</button>` : "";
    save.textContent = restore ? `确认恢复并发布 v${p.current.version + 1}` : original;
    (restore ? preview : edit).scrollIntoView({ block: "center" });
    feedback.textContent = "";
  };
  form.onsubmit = async event => {
    event.preventDefault();
    if (form.querySelector("fieldset").disabled || (save.disabled && (!event.submitter || event.submitter === save))) return;
    feedback.textContent = "";
    try {
      const op = practiceDecision(p, event.submitter?.value || "publish", new FormData(form), restore, revise);
      if (op.action === "reject" && !window.confirm("驳回后仅保留审核记录，确定驳回这份草稿？")) return;
      formBusy(dialog, true);
      await api(root + "/" + id, { method: "POST", body: JSON.stringify(op), signal });
      if (!dialog.open || signal.aborted) return;
      dialog.close();
      const release = op.action === "revise" ? `已合入经验 #${p.base.id} 并发布 v${p.base.version + 1}` : `已发布 v${p.current.version + 1}`;
      done({ reject: "已驳回草稿", pause: "已暂停下发，已领取的任务不受影响" }[op.action] ||
        `${release}，${op.mode === "compare" ? "开始随机对照" : "新任务匹配时可下发"}`);
    } catch (err) {
      if (dialog.open && !signal.aborted) feedback.textContent = err.message;
    } finally {
      formBusy(dialog, false);
    }
  };
}

const kinds = { knowledge: "知识", rule: "规则", skill: "技能", profile: "画像", summary: "总结", script: "脚本" };
const classes = { durable: "长期有效", unclassified: "待确认归属", transient: "临时信息", canonical: "业务数据" };
const scopes = { global: "全公司", api: "API", telegram: "Telegram", worker: "工作机" };

function candidateMethod(c) {
  if (c.Kind !== "skill") return null;
  try {
    const content = JSON.parse(c.Content);
    return content?.version === 1 && content.procedure && content.trigger && content.summary ? content : null;
  } catch { return null; }
}

export function candidateRows(items, { esc, fmtTime }) {
  if (!items?.length) return '<div class="empty">暂无待审核的学习候选。</div>';
  return items.map(c => `<article class="learning-row">
    <div class="learning-copy">
      <div class="learning-meta"><span class="pill blue">${esc(kinds[c.Kind] || c.Kind)}</span>
        <span>${esc(classes[c.MemoryClass] || c.MemoryClass)} · ${esc(scopes[c.Scope] || c.Scope)}</span>
        <time>${fmtTime(c.CreatedAt)}</time></div>
      <h3>${esc(c.Title)}</h3>
      <div class="subline">${esc((candidateMethod(c)?.summary || c.Content || "").slice(0, 140))}</div>
    </div>
    <button class="btn" data-learning-candidate="${c.ID}">核对内容</button>
  </article>`).join("");
}

export function candidateEditor(c, { esc }) {
  const skill = candidateMethod(c);
  const supported = ["knowledge", "rule"].includes(c.Kind) || Boolean(skill);
  const approve = c.MemoryClass === "durable" && c.Status === "pending" && supported;
  const classify = c.MemoryClass === "unclassified" && c.Status === "pending" && supported;
  const script = c.Kind === "script" && c.Scope === "global" && c.MemoryClass === "durable" && c.Status === "pending";
  const evidence = c.Evidence && Object.keys(c.Evidence).length ? JSON.stringify(c.Evidence, null, 2) : "";
  return `<form><fieldset>
    <div class="practice-source">
      <strong>${esc(c.Title)}</strong>
      <p>${esc(kinds[c.Kind] || c.Kind)} · ${esc(classes[c.MemoryClass] || c.MemoryClass)} · 适用范围 ${esc(scopes[c.Scope] || c.Scope)}</p>
      <p>来源 ${esc([c.SourceType, c.SourceRef].filter(Boolean).join(" · ") || "未记录")}</p>
      ${c.ReviewNote ? `<p>${esc(c.ReviewNote)}</p>` : ""}
    </div>
    ${skill ? methodHTML(skill, esc) : `<div class="learning-text">${esc(c.Content)}</div>`}
    ${evidence ? `<details><summary>查看来源证据</summary><pre class="learning-text">${esc(evidence)}</pre></details>` : ""}
    <p class="form-hint">${approve ? "请核对作用范围。发布后该内容将进入正式知识库。" :
      classify ? "先判断资料是否长期有效。确认归属后，还需单独审核发布。" :
      script ? `超级管理员可在私聊中让助手核对脚本候选 #${esc(String(c.ID))}，创建默认停用的工具草稿并测试。核对代码、权限和测试结果后，按版本确认启用。` :
      c.Kind === "script" ? "仅全公司范围的长期脚本候选可转为工具草稿。请核对适用范围并移除个人信息。" :
        "这类信息需要在对应业务工具中处理，不能直接发布到知识库。"}</p>
    <div class="form-error" role="alert"></div>
    <div class="inline-actions">
      ${approve ? '<button type="submit" value="approve" class="btn primary">批准发布</button>' : ""}
      ${classify ? '<button type="submit" value="classify" class="btn primary">标记为长期有效</button>' : ""}
      <button type="submit" value="reject" class="btn danger">驳回</button>
    </div>
  </fieldset></form>`;
}

export function openCandidate(c, { invoke, signal, done, ...ui }) {
  if (c?.Status !== "pending") return;
  const send = formTool(invoke);
  const dialog = openForm("审核候选 #" + c.ID, candidateEditor(c, ui), signal);
  dialog.classList.add("practice-dialog");
  const form = dialog.querySelector("form");
  form.onsubmit = async event => {
    event.preventDefault();
    const action = event.submitter?.value;
    if (!action || form.querySelector("fieldset").disabled) return;
    const feedback = form.querySelector("[role=alert]");
    if (action === "reject" && !window.confirm("确定驳回这条候选并移出待审列表？")) return;
    formBusy(dialog, true);
    feedback.textContent = "";
    try {
      const args = { id: c.ID };
      if (action === "classify") args.memory_class = "durable";
      const result = await send(action + "_learning_candidate", args);
      if (signal.aborted || !dialog.open) return;
      dialog.close();
      done(result.result);
    } catch (err) {
      if (!signal.aborted && dialog.open) feedback.textContent = err.message;
    } finally {
      formBusy(dialog, false);
    }
  };
}
