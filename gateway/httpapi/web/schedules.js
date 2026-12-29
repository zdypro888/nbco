import { formBusy, formTool, openForm } from "./team.js";

const weekdays = ["一", "二", "三", "四", "五", "六", "日"];
const receipts = {
  pending: "等待投递", processing: "投递中", delivered: "已送达", suppressed: "已跳过",
  cancelled: "已取消", failed: "投递失败",
};

export function scheduleFilter(id = 0) {
  return { status: id ? "all" : "active", query: id ? `#${id}` : "", offset: 0, limit: 15 };
}

export function schedulePath(page) {
  const params = new URLSearchParams({ status: page.status, limit: page.limit, offset: page.offset });
  if (page.query) params.set("q", page.query);
  return `/api/schedules?${params}`;
}

// A schedule firing and its individual delivery can complete at different
// times. Refresh only the visible page, including a receipt still in flight.
export function nextScheduleCheck(data, retries = 0) {
  const serverTime = Date.parse(data.server_time);
  const now = Number.isFinite(serverTime) ? serverTime : Date.now();
  const retry = Math.min(30000, 1500 * 2 ** retries);
  let delay = Infinity;
  for (const row of data.schedules || []) {
    if (row.last_delivery === "pending" || row.last_delivery === "processing") delay = Math.min(delay, retry);
    if (row.status !== "active") continue;
    const until = Date.parse(row.fire_at) - now;
    if (Number.isFinite(until)) delay = Math.min(delay, until > 0 ? until + 500 : retry);
  }
  return delay;
}

export function watchSchedules(initial, read, render, signal) {
  let previous = initial;
  let retries = 0;
  let deadline = Date.now() + nextScheduleCheck(initial);
  if (!Number.isFinite(deadline) || signal.aborted) return;
  let running = false;
  let timer;
  function arm() {
    clearTimeout(timer);
    if (document.hidden || signal.aborted || running || !Number.isFinite(deadline)) return;
    // Avoid setTimeout overflow for distant dates.
    const wait = Math.max(0, deadline - Date.now());
    timer = setTimeout(wait > 2147483647 ? arm : check, Math.min(wait, 2147483647));
  }
  async function check() {
    if (signal.aborted || document.hidden || running) return;
    running = true;
    let data;
    try {
      data = await read();
    } catch {
      deadline = Date.now() + 30000;
    } finally {
      running = false;
    }
    if (signal.aborted) return;
    if (data) {
      const changed = data.has_more !== previous.has_more || data.timezone !== previous.timezone ||
        JSON.stringify(data.schedules) !== JSON.stringify(previous.schedules);
      retries = changed ? 0 : Math.min(retries + 1, 5);
      previous = data;
      deadline = Date.now() + nextScheduleCheck(data, retries);
      if (changed) render(data);
    }
    arm();
  }
  signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
  document.addEventListener("visibilitychange", arm, { signal });
  arm();
}

export function scheduleSection(state, rows, { esc, icon }) {
  const { status, query } = state.schedulePage;
  const statuses = [["active","已启用"],["done","已结束"],["cancelled","已取消"],["all","全部"]];
  return `<section class="surface section">
    <div class="section-head"><h2>提醒与自动化</h2><span class="spacer"></span>
      <button type="button" class="btn primary" data-action="create-schedule">${icon("plus")}新建提醒</button></div>
    <form id="schedule-search" class="board-search directory-search" role="search" aria-label="查找提醒">
      <select name="status" aria-label="日程状态">${statuses.map(([key,title]) =>
        `<option value="${key}" ${status === key ? "selected" : ""}>${title}</option>`).join("")}</select>
      <input type="search" name="q" aria-label="提醒内容或编号" maxlength="120" placeholder="内容、创建人或 #编号" value="${esc(query)}">
      <button class="btn">查找</button>
      ${query || status !== "active" ? '<button type="button" class="btn subtle" data-action="reset-schedules">重置</button>' : ""}
    </form>
    <div id="schedule-results">${scheduleResults(state, rows, esc)}</div>
  </section>`;
}

export function scheduleResults(state, rows, esc) {
  const { status, query, offset, limit, more } = state.schedulePage;
  return `${state.scheduleMessage ? `<div class="result ok" role="status">${esc(state.scheduleMessage)}</div>` : ""}
    ${rows || `<div class="empty" role="status">${query || status !== "active" ? "没有符合条件的日程。" : "还没有启用的日程。可以新建一条提醒，或在对话中安排自动化。"}</div>`}
    ${more || offset ? `<footer class="board-pager"><span>第 ${offset / limit + 1} 页</span>
      <button class="btn" data-schedule-offset="${offset-limit}" ${offset ? "" : "disabled"}>上一页</button>
      <button class="btn" data-schedule-offset="${offset+limit}" ${more ? "" : "disabled"}>下一页</button></footer>` : ""}`;
}

export function frequency(s, zone) {
  if (s.kind === "once") return "单次";
  if (s.kind === "repeat") {
    const seconds = Number(s.interval_s);
    if (!Number.isSafeInteger(seconds) || seconds <= 0) return "提醒间隔待核对";
    return seconds % 3600 === 0 ? `每 ${seconds / 3600} 小时` :
      seconds % 60 === 0 ? `每 ${seconds / 60} 分钟` : `每 ${seconds} 秒`;
  }
  if (s.kind !== "daily") return "提醒规则待核对";
  if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(s.daily_at)) return "提醒时间待核对";
  if (s.weekdays && !/^[1-7](,[1-7])*$/.test(s.weekdays)) return "提醒日期待核对";
  const days = !s.weekdays ? "每天" : s.weekdays === "1,2,3,4,5" ? "周一至周五" :
    "每周" + s.weekdays.split(",").map(d => weekdays[Number(d)-1]).join("、");
  return `${days} ${s.daily_at}` + (zone ? `（${zone}）` : "");
}

export function scheduleActions(s, user, esc) {
  const owner = s.created_by === user.id || user.is_superadmin;
  const optional = s.targets_viewer && s.recipient_policy === "optional";
  let receipt = receipts[s.last_delivery];
  if (s.last_delivery_issue === "telegram_blocked" && ["failed", "suppressed"].includes(s.last_delivery)) {
    receipt += "。当时 Telegram 机器人被屏蔽。解除屏蔽后可在私聊发送 /start 恢复后续提醒，旧消息不会补发。";
  }
  return `${receipt ? `<p class="form-hint">最近一次给我的投递 · ${receipt}</p>` : ""}
    ${s.status === "active" ? `<div class="form schedule-controls">
      ${optional && !s.delivery_enabled ? '<p class="form-hint">你已关闭这条提醒，恢复接收后会从下次触发开始投递。</p>' : ""}
      ${owner ? '<button class="btn" data-action="edit-schedule">调整时间</button>' : ""}
      ${optional ? `<button class="btn" data-action="subscribe-schedule">${s.delivery_enabled ? "仅我停止接收" : "恢复接收"}</button>` : ""}
      ${owner ? `<button class="btn danger" data-action="cancel-schedule">${s.target === "self" ? "取消提醒" : "取消共享日程"}</button>` : ""}
    </div>` : ""}
    <p><a class="task-link" data-action="open-schedule" data-id="${s.id}" href="?view=schedules&amp;schedule=${s.id}">日程链接 #${esc(s.id)}</a></p>`;
}

function localTime(value) {
  const d = new Date(value);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

export function scheduleInput(action, s, values, now = Date.now()) {
  const common = s ? { schedule_id: s.id, expected_generation: s.occurrence_generation } : {};
  if (action === "cancel-schedule") return ["cancel_schedule", common];
  if (action === "subscribe-schedule") {
    return ["set_schedule_subscription", { scope: "schedule", schedule_id: s.id, enabled: !s.delivery_enabled }];
  }
  const message = values.get("message")?.trim();
  if (!s && !message) throw new Error("请填写提醒内容。");
  const kind = s?.kind || values.get("kind");
  if (kind === "daily") {
    const days = values.getAll("day");
    const daily_at = values.get("daily_at");
    if (!daily_at || !days.length) throw new Error("请选择时间和每周提醒的日期。");
    const timing = { daily_at, weekdays: days.length === 7 ? "" : days.join(",") };
    if (s) return ["update_schedule", { ...common, ...timing }];
    return ["schedule_recurring_push", { ...timing, content: message, mode: "message", target: "self" }];
  }
  const raw = values.get("at");
  const at = new Date(raw);
  if (!raw || !(at.getTime() > now) || localTime(at) !== raw) throw new Error("请选择有效的未来时间。");
  if (kind === "repeat") {
    const seconds = Number(values.get("interval"));
    if (!Number.isSafeInteger(seconds) || seconds < 60) throw new Error("间隔至少为 60 秒。");
    const timing = { first_at: at.toISOString(), interval_seconds: seconds };
    if (s) return ["update_schedule", { ...common, ...timing }];
    return ["schedule_repeating", { ...timing, message }];
  }
  return s ? ["update_schedule", { ...common, at: at.toISOString() }] :
    ["schedule_once", { at: at.toISOString(), message }];
}

export function scheduleReceipt(action, result, fmtTime) {
  const { schedule_id: id, enabled, fire_at: at } = result.data || {};
  if (!id) return "操作已保存，请刷新日程核对。";
  if (action === "cancel-schedule") return `已取消日程 #${id}。`;
  if (action === "subscribe-schedule") return `已${enabled ? "恢复" : "停止"}接收日程 #${id}，其他人的设置不变。`;
  const status = action === "edit-schedule" ? "已调整" : "已创建";
  return `${status}提醒 #${id}。${at ? `下次提醒为本地时间 ${fmtTime(at)}。` : ""}`;
}

export function editSchedule(action, s, { invoke, signal, onSaved, esc, zone, label, target, fmtTime }) {
  const cancel = action === "cancel-schedule";
  const subscription = action === "subscribe-schedule";
  const edit = !cancel && !subscription;
  const title = cancel ? "确认取消日程" : subscription ? "个人接收设置" : s ? "调整时间" : "新建提醒";
  const submit = cancel ? "确认取消日程" : subscription ? (s.delivery_enabled ? "仅我停止接收" : "恢复接收") : s ? "保存时间" : "创建提醒";
  const days = s?.weekdays?.split(",");
  const start = localTime(s?.fire_at || Date.now()+3600000);
  const send = formTool(invoke);
  const dialog = openForm(title, `<form><fieldset>
    ${s ? `<p><strong>#${s.id} ${esc(label)}</strong><br>接收人 · ${esc(target)}</p>` :
    `<p>仅提醒我，按原文发送。没有绑定 Telegram 时可在站内通知查看。</p>
      <label class="field">提醒内容<textarea name="message" class="textarea" required maxlength="2000" autofocus placeholder="例如提交本周进度"></textarea></label>
      <label class="field">重复方式<select class="select" name="kind">
        <option value="once">单次</option><option value="daily">每天或每周</option><option value="repeat">固定间隔</option>
      </select></label>`}
    ${edit ? `
      <div data-part="at">
        <label class="field">下次提醒（本地时间）<input type="datetime-local" class="input" name="at" required value="${start}"></label>
        <div class="toolbar time-shortcuts"><button type="button" class="btn" data-delay="10">10 分钟后</button>
          <button type="button" class="btn" data-delay="60">1 小时后</button>
          <button type="button" class="btn" data-delay="morning">明早 9 点</button></div>
      </div>
      <label class="field" data-part="interval">间隔秒数<input type="number" class="input" name="interval" min="60" required value="${esc(s ? s.interval_s || "" : 3600)}"></label>
      <div data-part="daily"><label class="field">提醒时刻（公司时区 ${esc(zone)}）<input class="input" type="time" name="daily_at" required value="${esc(s ? s.daily_at || "" : "09:00")}"></label>
        <div class="toolbar time-shortcuts"><button type="button" class="btn" data-days="7">每天</button>
          <button type="button" class="btn" data-days="5">周一至周五</button></div>
        <div class="week-selection" role="group" aria-label="选择星期">${weekdays.map((day, i) =>
          `<label><input type="checkbox" name="day" value="${i+1}" aria-label="周${day}" ${!days || days.includes(String(i+1)) ? "checked" : ""}><span>${day}</span></label>`).join("")}</div>
      </div>
      ${s ? '<p class="form-hint">只调整触发时间，接收人、内容和历史记录会保留。</p>' : ""}` :
    subscription ? '<p>只调整你的接收偏好，其他人的日程不变。</p>' :
      '<p>将停止这条日程对所有接收人的后续提醒。已发出的通知仍会保留。</p>'}
    <div class="form-error" role="alert"></div>
    <button type="submit" class="btn ${cancel ? "danger" : "primary"}">${submit}</button>
  </fieldset></form>`, signal);
  const form = dialog.querySelector("form");
  const render = () => {
    const kind = s?.kind || form.elements.kind.value;
    for (const el of form.querySelectorAll("[data-part]")) {
      el.hidden = el.dataset.part === "daily" ? kind !== "daily" : el.dataset.part === "interval" ? kind !== "repeat" : kind === "daily";
      for (const input of el.querySelectorAll("input")) input.disabled = el.hidden;
    }
  };
  if (edit) render();
  form.onchange = event => { if (event.target.name === "kind") render(); };
  form.onclick = event => {
    const { delay, days } = event.target.dataset;
    if (delay) {
      const next = new Date();
      if (delay === "morning") { next.setDate(next.getDate()+1); next.setHours(9,0,0,0); }
      else next.setMinutes(next.getMinutes()+Number(delay));
      form.elements.at.value = localTime(next);
    }
    if (days) for (const el of form.querySelectorAll("[name=day]")) el.checked = Number(el.value) <= Number(days);
  };
  form.onsubmit = async event => {
    event.preventDefault();
    const error = form.querySelector("[role=alert]");
    if (form.querySelector("fieldset").disabled) return;
    error.textContent = "";
    try {
      const input = scheduleInput(action, s, new FormData(form));
      formBusy(dialog, true);
      const result = await send(...input);
      if (signal.aborted) return;
      dialog.close();
      await onSaved(result.data?.schedule_id, scheduleReceipt(action, result, fmtTime));
    } catch (err) {
      if (signal.aborted) return;
      error.textContent = err.message;
      if (err.type === "schedule_changed") form.querySelector("[type=submit]").disabled = true;
    } finally {
      formBusy(dialog, false);
    }
  };
}
