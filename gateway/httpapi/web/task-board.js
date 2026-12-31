import { avatar } from "./shell.js";

const primaryFilters = new Set(["all", "review", "overdue"]);
const filters = [
  ["all", "全部在办"], ["review", "待我验收"], ["soon", "24 小时内"], ["overdue", "逾期"],
  ["input", "待补充"], ["blocked", "前置阻塞"], ["submitted", "已提交"], ["history", "历史"],
];

export function newTaskBoard() {
  return { filter: "all", role: "all", query: "", offset: 0, page: null, error: "", busy: false, version: 0 };
}

export function taskScope(params, label = "") {
  const ids = {};
  const labels = [];
  for (const [name, title] of [["project_id", "项目"], ["assignee_id", "负责人"]]) {
    const id = Number(params.get(name));
    if (!Number.isSafeInteger(id) || id < 1) continue;
    ids[name] = id;
    labels.push(`${title} #${id}`);
  }
  return labels.length ? { ids, label: [labels.join(" · "), label].filter(Boolean).join(" ") } : null;
}

// Counts are computed by the server across the full authorized set. A task
// can need input AND be overdue. Never derive totals by summing the tabs.
export async function loadBoardPage(board, compact, api) {
  const version = ++board.version;
  const limit = compact ? 6 : 20;
  board.busy = true;
  board.error = "";
  const params = new URLSearchParams({ filter: board.filter, role: board.role, limit, offset: board.offset, ...board.scope?.ids });
  if (board.query) params.set("q", board.query);
  try {
    let page = await api(`/api/task-board?${params}`);
    if (version !== board.version) return false;
    // Exact links should keep working when a task moves into history.
    if (board.exact && !page.tasks.length && page.counts.history && board.filter === "all") {
      board.filter = "history";
      params.set("filter", "history");
      page = await api(`/api/task-board?${params}`);
      if (version !== board.version) return false;
    }
    // The last item on this page may have just left the queue.
    if (board.offset && !page.tasks.length) {
      board.offset = Math.max(0, Math.ceil(page.counts[board.filter] / limit) - 1) * limit;
      params.set("offset", board.offset);
      page = await api(`/api/task-board?${params}`);
      if (version !== board.version) return false;
    }
    board.page = page;
  } catch (err) {
    if (version !== board.version) return false;
    board.page = null;
    board.error = err.message || "读取任务失败";
  } finally {
    if (version === board.version) board.busy = false;
  }
  return true;
}

// An inbox arrival is a reason to re-read, never evidence of a task change.
// Use a detached page so a background failure cannot clear the visible rows.
export function watchTaskBoard(owner, api, render) {
  const { board, controller: { signal } } = owner;
  const compact = owner.route === "command";
  let timer;
  let running = false;
  let dirty = false;
  let retry = false;
  const busy = () => owner.loading || board.busy || [...owner.taskDrafts.values()].some(d => d.pending);
  function schedule(delay = 200) {
    clearTimeout(timer);
    if (dirty && !running && !document.hidden && !signal.aborted) timer = setTimeout(check, delay);
  }
  async function check() {
    if (signal.aborted || document.hidden || owner.board !== board) return;
    if (busy()) return schedule(500);
    dirty = false;
    running = true;
    const version = board.version;
    const fresh = { ...board };
    await loadBoardPage(fresh, compact, path => api(path, { quiet: true, signal }));
    running = false;
    if (signal.aborted || owner.board !== board) return;
    if (version !== board.version) return schedule();
    if (busy() || document.hidden) {
      dirty = true;
      return schedule();
    }
    if (!fresh.page) {
      dirty ||= !retry;
      retry = true;
      return schedule(5000);
    }
    retry = false;
    const previous = board.page;
    if (board.filter !== fresh.filter || board.offset !== fresh.offset ||
        JSON.stringify(previous?.counts) !== JSON.stringify(fresh.page.counts) ||
        JSON.stringify(previous?.tasks) !== JSON.stringify(fresh.page.tasks)) {
      Object.assign(board, fresh);
      render(previous);
    }
    schedule();
  }
  function refresh() {
    retry = false;
    dirty = true;
    schedule();
  }
  owner.inbox.changes.addEventListener("arrival", refresh, { signal });
  document.addEventListener("visibilitychange", () => schedule(), { signal });
  globalThis.addEventListener?.("online", refresh, { signal });
  signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
}

export function taskTiming(task, asOf, fmtTime) {
  if (task.status === "done") return { text: `${fmtTime(task.submitted_at || task.updated_at)} 提交` };
  if (["accepted", "split", "cancelled"].includes(task.status)) return { text: `${fmtTime(task.updated_at)} 更新` };
  const due = Date.parse(task.deadline);
  if (!Number.isFinite(due)) return { text: "未设截止时间" };
  const delta = due - Date.parse(asOf);
  if (delta >= 0 && delta <= 86400000) {
    const minutes = Math.ceil(delta / 60000);
    return { tone: "soon", text: minutes > 60 ? `${Math.ceil(minutes / 60)} 小时内到期` : (minutes ? `${minutes} 分钟内到期` : "即将到期") };
  }
  if (delta < 0) {
    const hours = Math.floor(-delta / 3600000);
    const age = hours >= 24 ? `${Math.floor(hours / 24)} 天` : hours ? `${hours} 小时` : `${Math.floor(-delta / 60000)} 分钟`;
    return { tone: "late", text: delta > -60000 ? "刚刚逾期" : `逾期 ${age}` };
  }
  return { text: `${fmtTime(task.deadline)} 截止` };
}

function taskRow(task, asOf, selected, { esc, fmtTime, statusPill, icon }) {
  const timing = taskTiming(task, asOf, fmtTime);
  const active = selected?.kind === "task" && Number(selected.id) === task.id;
  const pending = Number(task.remaining_dependencies || 0);
  const details = [`#${task.id}`, task.assignee_name || "未指定"];
  if (task.last_rejection) details.push(task.status === "done" ? "已重新提交" : "已退回修改");
  if (pending) details.push(`${pending} 项前置未通过`);
  if (task.execution?.dispatch_paused) details.push("已暂停派发");
  if (task.execution?.failures) details.push(`执行失败 ${task.execution.failures} 次`);
  return `<button type="button" class="task-line assigned" data-select-kind="task" data-id="${task.id}" aria-pressed="${active}" aria-controls="inspector">
    ${avatar(task.assignee_name, esc)}
    <span class="task-main">
      <span class="task-title">${task.priority === "high" ? '<span class="priority-high">高</span>' : ""}${esc(task.title)}</span>
      <span class="task-caption">${esc(details.join(" · "))}</span>
    </span>
    <span class="task-state">${statusPill(task.status)}
      <span class="task-time ${timing.tone || ""}" title="${fmtTime(task.deadline)}">${esc(timing.text)}</span>
    </span>
    ${icon("chevron-right")}
  </button>`;
}

export function renderTaskBoard(board, compact, selected, ui) {
  const { esc, icon, fmtTime } = ui;
  const { page, role, query } = board;
  const heading = compact ? "当前任务" : "任务看板";
  const header = `<header class="board-heading"><h2>${heading}</h2>
    <span class="board-asof">${page ? `${fmtTime(page.as_of)} 更新` : ""}</span>
    <div class="board-tools">
      ${compact ? `<button class="text-link" data-route="tasks">全部任务 ${icon("arrow-right")}</button>` : ""}
      ${compact ? "" : `<button type="button" class="btn" data-action="followups" ${ui.followups == null ? "hidden" : ""}>
        ${icon("messages")}群聊跟进 <span class="pill blue" ${ui.followups ? "" : "hidden"}>${esc(ui.followups)}</span></button>`}
      ${!compact && ui.canCreate ? `<button type="button" class="btn primary" data-action="compose-task">${icon("plus")}创建任务</button>` : ""}
    </div>
  </header>`;
  const search = compact ? "" : `${board.scope ? `<div class="board-scope">${esc(board.scope.label)} · 仅显示你可见的任务</div>` : ""}
  <form id="board-search" class="board-search" role="search" aria-label="筛选工作">
    <select aria-label="责任范围" name="role">
      ${[["all", "全部可见"], ["mine", "负责或协作"], ["assigned", "我分配的"], ["watching", "关注或验收"]].map(([id, label]) =>
        `<option value="${id}" ${role === id ? "selected" : ""}>${label}</option>`).join("")}
    </select>
    <input name="q" type="search" maxlength="120" aria-label="任务名称、编号或人名" placeholder="搜索任务" value="${esc(query)}">
    <button class="btn" type="submit" aria-label="筛选任务">${icon("search")}<span>筛选</span></button>
    ${board.scope || query || role !== "all" ? `<button type="button" class="btn subtle" aria-label="重置筛选" data-action="board-clear">${icon("x")}<span>重置</span></button>` : ""}
  </form>`;
  return header + search + `<div id="board-results">${renderTaskRows(board, compact, selected, ui)}</div>`;
}

export function renderTaskRows(board, compact, selected, ui) {
  const { esc, icon } = ui;
  const { page, offset, filter, role, query } = board;
  if (!page) {
    return (board.error ?
      `<div class="empty" role="alert">${esc(board.error)} <button class="btn" data-action="board-retry">重试</button></div>` :
      '<div class="empty" role="status">正在加载任务…</div>');
  }
  if (compact && !page.counts.all && filter === "all" && !query && role === "all") {
    const history = page.counts.history || 0;
    const title = history ? "当前没有在办任务" : ui.canCreate ? "从第一项任务开始" : "这里是你的工作清单";
    const hint = history ? "已完成、取消和拆分的任务仍可在历史中查看。" : ui.canCreate ?
      "可以先给自己建一项任务，也可以邀请成员协作。分给其他人的任务交付后，会回到这里等你验收。" :
      "收到派单后，在这里记录进度、提交文件和查看验收意见。";
    return `<div class="board-start"><h3>${title}</h3><p>${hint}</p>
      <div class="toolbar">
        ${ui.canCreate ? `<button class="btn primary" data-action="compose-task">${icon("plus")}创建任务</button>` : ""}
        ${history ? `<button class="btn" data-action="board-history">查看历史 · ${history}</button>` : ""}
        ${!history && ui.canInvite ? `<button class="btn" data-action="invite-member">${icon("users")}邀请成员</button>` : ""}
        <button class="btn" data-action="draft-goal">${icon("messages")}请助手拆解目标</button>
      </div></div>`;
  }
  const total = page.counts[filter];
  const end = offset + page.tasks.length;
  const controls = filters
    .filter(([key], index) => !compact || (key !== "history" && (index < 4 || key === filter || page.counts[key] > 0)))
    .map(([key, label]) => {
      const count = page.counts[key] ?? 0;
      const value = count || key === filter ? ` <b>${count}</b>` : "";
      return `<button type="button" ${!compact && !primaryFilters.has(key) ? "data-secondary " : ""}data-board-filter="${key}"${key === "overdue" && count > 0 ? ' class="urgent"' : ""} aria-pressed="${filter === key}">${label}${value}</button>`;
    }).join("");
  const selectedLabel = filters.find(([key]) => key === filter)?.[1] || "";
  const other = compact ? "" : `<label class="board-more${primaryFilters.has(filter) ? "" : " active"}">
    <select data-more-filters aria-label="更多任务状态">
      <option value="" disabled ${primaryFilters.has(filter) ? "selected" : ""}>更多</option>
      ${filters.filter(([key]) => !primaryFilters.has(key)).map(([key, label]) =>
        `<option value="${key}" ${filter === key ? "selected" : ""}>${label} · ${page.counts[key] ?? 0}</option>`).join("")}
    </select><span aria-hidden="true">${primaryFilters.has(filter) ? "更多" : selectedLabel}</span>${icon("chevron-down")}
  </label>`;
  const rows = page.tasks.map(task => taskRow(task, page.as_of, selected, ui)).join("");
  return `<div class="board-filters ${compact ? "compact" : ""}" role="group" aria-label="任务筛选">${controls}${other}</div>
    ${rows || `<div class="empty" role="status">${board.exact ? "任务不存在或已不可见。" :
      filter === "all" && !query && role === "all" ? "当前没有在办任务。" : "当前条件下没有任务。"}</div>`}
    ${total > page.limit ? `<footer class="board-pager">
      <span aria-live="polite">${offset + 1}–${end} / ${total}</span>
      <button class="btn" data-board-offset="${offset - page.limit}" ${offset <= 0 ? "disabled" : ""}>上一页</button>
      <button class="btn" data-board-offset="${offset + page.limit}" ${end >= total ? "disabled" : ""}>下一页</button>
    </footer>` : ""}`;
}

const dispatchLabels = new Map([["pause", "暂停派发"], ["resume", "恢复派发"], ["retry", "提前重试"]]);

export function dispatchHTML(task, esc) {
  const run = task?.execution;
  if (!run?.dispatch_version || !Array.isArray(run.dispatch_actions)) return "";
  return run.dispatch_actions.filter(name => dispatchLabels.has(name)).map(name =>
    `<button class="btn" type="button" data-action="adjust-dispatch" data-id="${esc(task.id)}" data-version="${esc(run.dispatch_version)}" data-control="${name}">${dispatchLabels.get(name)}</button>`
  ).join("");
}

export function sendDispatch(api, { id, action, version, signal }) {
  if (!Number.isSafeInteger(Number(id)) || Number(id) < 1 || String(Number(id)) !== String(id) ||
      !dispatchLabels.has(action) || !version || signal?.aborted) throw new Error("请刷新后核对派发状态。");
  return api(`/api/tasks/${id}/dispatch`, { method: "POST", signal, body: JSON.stringify({ action, version }) });
}
