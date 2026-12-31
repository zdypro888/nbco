import { openForm, formBusy, formTool } from "./team.js";

const inputs = [
  ["price_rise_pct", "单价涨幅（%）", 1, 1000],
  ["quantity_rise_pct", "购买量涨幅（%）", 1, 1000],
  ["history_months", "回看月数", 1, 12],
  ["match_days", "补票相差天数", 0, 90],
];
const key = text => (text || "").normalize("NFKC").toLowerCase().replace(/\s/g, "");

export function reviewSummary(s) {
  return `单价 +${s.price_rise_pct}% · 数量 +${s.quantity_rise_pct}% · 前 ${s.history_months} 个月 · 补票${s.match_days ? "前后 "+s.match_days+" 天" : "限同日"}`;
}

export function publishedGuidance(policies, category) {
  const active = (policies || []).filter(p => p.status === "active" && !p.require_note &&
    (!p.category || key(p.category) === key(category)));
  const override = active.some(p => p.settings && p.category);
  return active.filter(p => !p.settings || p.category || !override);
}

export function impactView(v, esc) {
  const b = v.baseline, t = v.trial;
  const row = (name, before, after) => `<span>${name}</span><b>${before}</b>${t ? `<b>${after}</b>` : ""}`;
  return `<strong>${esc(v.month)} · ${v.sample} 笔费用</strong>
    <div class="ex-impact${t ? "" : " single"}">
      ${row("按经办人逐笔回放", "现行", "试算")}
      ${row("提醒总笔数", b.flagged, t?.flagged)}
      ${row("单价提醒 / 可比", b.price.alerts+" / "+b.price.comparable, t && t.price.alerts+" / "+t.price.comparable)}
      ${row("数量提醒 / 可比", b.quantity.alerts+" / "+b.quantity.comparable, t && t.quantity.alerts+" / "+t.quantity.comparable)}
      ${row("有候选原单 / 待核凭据", b.matched_receipts+" / "+v.pending_receipts, t && t.matched_receipts+" / "+v.pending_receipts)}
    </div>
    ${!v.sample ? "<p>这个范围当月没有记录，无法判断调整效果。</p>" : t ? `<p>新增提醒 ${v.added} 笔，减少 ${v.removed} 笔。${v.other_changed ? "另有 "+v.other_changed+" 笔其他分类的提醒变化。":""}</p>` : ""}
    ${v.previously_flagged ? `<p>当时实际提醒 ${v.previously_flagged} 笔，已说明入账 ${v.explained} 笔，其中重复说明 ${v.repeated_explanations} 笔。</p>` : ""}
    <small>按消费日期重算。单价和数量提醒可能重叠，候选原单仍需人工核对。</small>`;
}

export function reviewDialog(view, ui, category = "", rule = null) {
  if (!view.team || (rule && !ui.me.is_superadmin)) return;
  const {esc, signal, api, invoke, reload} = ui;
  const {policies, review_defaults: defaults, entries} = view.report;
  const categories = [...new Set([...(policies || []), ...entries].map(p=>p.category).filter(Boolean))];
  const dialog = openForm(rule ? "发布费用核对策略" : "调整核对策略", `<form><fieldset>
    ${rule ? `<strong>#${rule.id} · ${esc(rule.category || "通用策略")}</strong>
      ${rule.body === reviewSummary(rule.settings) ? "" : `<p>${esc(rule.body)}</p>`}
      <b>拟发布 · ${esc(reviewSummary(rule.settings))}</b>` :
    `<label class="field">适用分类<input class="input" name="category" maxlength="32" list="ex-scope" value="${esc(category)}" placeholder="留空调整通用策略"></label>
      <datalist id="ex-scope">${categories.map(c=>`<option value="${esc(c)}"></option>`).join("")}</datalist>`}
    <p data-current></p>
    ${rule ? "" : `<div class="ex-grid" data-fields>${inputs.map(([name,title,min,max]) =>
      `<label class="field">${title}<input class="input" name="${name}" inputmode="numeric" type="number" min="${min}" max="${max}" required></label>`).join("")}</div>
      <small>单价对比已入账加权均价，购买量对比各月最高值，缺月不比较数量。补票填 0 限同日。</small>`}
    <div class="ex-review-buttons">
      <button class="btn" data-preview type="button">试算 ${esc(view.month)}</button>
      ${rule ? "" : '<button class="btn" data-advice type="button">AI 建议并试算</button>'}
    </div>
    <div class="ex-checks" data-impact aria-live="polite" hidden></div>
    <p data-reason hidden></p>
    ${rule ? '<label><input type="checkbox" required> 已核对范围和试算结果，确认发布</label>' :
      '<label class="field">调整说明（发布后全员可见）<textarea name="body" class="textarea" maxlength="240" placeholder="可说明适用情形和调整依据，不含个人信息。留空使用参数摘要。"></textarea></label>'}
    <div class="form-error" role="alert"></div>
    <button type="submit" class="btn primary" disabled>${rule ? "确认发布" : "提交审核"}</button>
  </fieldset></form>`, signal);
  dialog.classList.add("ex-dialog","ex-review");
  const find = sel => dialog.querySelector(sel);
  const form = find("form"), fields = form.elements, fieldset = find("fieldset"), save = find("[type=submit]");
  const impact = find("[data-impact]"), reason = find("[data-reason]"), error = find("[role=alert]");
  const run = formTool(invoke);
  const scope = () => rule ? rule.category : fields.category.value.trim();
  const settings = () => rule ? rule.settings : Object.fromEntries(inputs.map(([name]) => [name, fields[name].valueAsNumber]));
  const fill = values => inputs.forEach(([name]) => {fields[name].value = values[name];});
  let reviewed = null;
  const invalidate = () => {
    reviewed = null;
    save.disabled = true;
    impact.hidden = reason.hidden = true;
    error.textContent = "";
  };
  const showCurrent = () => {
    invalidate();
    const current = publishedGuidance(policies,scope()).find(p=>p.settings);
    const values = current?.settings || defaults;
    const mode = current ? "现行 #"+current.id : "系统默认";
    find("[data-current]").textContent = mode+" · "+reviewSummary(values);
    if (!rule) fill(values);
  };
  const preview = async suggest => {
    if (!rule && !suggest && !form.reportValidity()) return;
    invalidate();
    if (rule) find("input[type=checkbox]").checked = false;
    impact.hidden = false;
    impact.textContent = suggest ? "正在分析匿名汇总数据…" : "正在试算…";
    fieldset.disabled = true;
    try {
      const {data} = await run("preview_expense_policy", {
        month:view.month, category:scope(), ...(suggest ? {suggest:true} : {settings:settings()}),
      });
      if (signal.aborted || !dialog.open) return;
      const v = data.preview;
      if (suggest && v.proposed) fill(v.proposed);
      const replacement = v.replace_id ? `发布后将替换同一范围的策略 #${v.replace_id}。` :
        v.category ? "发布后该分类单独比较，不再参与通用策略的历史均价与数量计算。" : "只影响没有专项策略的分类。";
      find("[data-current]").textContent = "现行 · "+reviewSummary(v.current);
      impact.innerHTML = impactView(v,esc)+(v.trial ? `<p>${replacement}已入账记录不变。</p>` : "");
      if (suggest) {
        reason.hidden = false;
        reason.textContent = (v.proposed ? "AI 建议已填入，仍需审核。":"AI 建议保留现状。")+data.reason;
      }
      if (v.trial) {
        reviewed = v;
        save.disabled = false;
      }
    } catch (err) {
      impact.hidden = true;
      error.textContent = err.message;
    } finally {
      fieldset.disabled = false;
    }
  };
  showCurrent();
  find("[data-preview]").onclick = () => preview(false);
  if (rule) void preview(false);
  else {
    fields.category.oninput = showCurrent;
    find("[data-fields]").oninput = invalidate;
    find("[data-advice]").onclick = () => preview(true);
  }
  form.onsubmit = async event => {
    event.preventDefault();
    if (!reviewed || fieldset.disabled || scope() !== reviewed.category ||
        inputs.some(([name]) => settings()[name] !== reviewed.proposed[name])) {
      error.textContent = "请先按当前参数试算。";
      return;
    }
    formBusy(dialog,true);
    try {
      if (rule) {
        await api("/api/expenses/policies/"+rule.id, {method:"POST",body:JSON.stringify({action:"publish",replace_id:reviewed.replace_id})});
      } else {
        await view.send("propose_expense_policy",{category:scope(),settings:settings(),body:fields.body.value.trim() || reviewSummary(settings())});
      }
      if (!signal.aborted) {
        dialog.close();
        view.notice = rule ? "核对策略已发布。" : "已送审，发布前不生效。";
        void reload();
      }
    } catch (err) {
      formBusy(dialog,false);
      error.textContent = err.message;
    }
  };
}
