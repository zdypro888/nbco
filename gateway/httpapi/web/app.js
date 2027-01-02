import { scheduleFilter, schedulePath, scheduleSection, scheduleResults, watchSchedules, frequency, scheduleActions, editSchedule } from "./schedules.js";
import { newTaskBoard, taskScope, loadBoardPage, renderTaskBoard, renderTaskRows, watchTaskBoard, dispatchHTML, sendDispatch } from "./task-board.js";
import { requestJSON, sessionTokenStore, newRequestID } from "./http-client.js";
import { onShellEvent, restoreAppearance, setAppearance, pagesFor, renderShell, morePages, greeting, shortcuts, agenda, labelTables, statusAppearance, materialAppearance } from "./shell.js";
import { bindWorkspaceTheme, shelf, choosePage, refreshPages, rememberPage, pageList, normalizeWorkspacePage, goalRequest, bindComposer, assistantScope, startPageDraft } from "./workspace.js";
import { mountLogin } from "./login.js";
import { composeTask } from "./task-compose.js";
import { openFollowups, watchFollowups } from "./task-followups.js";
import { taskDraft, actionInput, taskActionsHTML, fileSummary, loadActivity, taskUpdatesHTML } from "./task-detail.js";
import { uploadBatch, sendBatch } from "./uploads.js";
import { evalPanel, evalAction } from "./evals.js";
import { openExtensions } from "./extensions.js";
import { mountWaits } from "./waits.js";
import { mountToday, openDayMaterial, openDayEntry } from "./today.js";
import { newExpenses, loadExpenses, mountExpenses } from "./expenses.js";
import { loadWorkspaceAssets, historyMessages, showHistory, newTopic } from "./assistant.js";
import { modelIndicator, modelReport, privateRouteText, checkSavedModel, workerConnection, workerRoutes, workerSummary, workerDiagnostics } from "./model-check.js";
import { unreadLabel, watchInbox, openInbox } from "./inbox.js";
import { learningTabs, practicePath, practicePanel, openPractice, candidateRows, openCandidate } from "./learning.js";
import { inviteMember, openForm, showWorkerBinding, workerDownloads } from "./team.js";

import {
  newDirectory, moveDirectory, readDirectory, directorySearch, directoryPager,
  memberRows, resourceRows, fileRows, ownMaterial, visibleMaterials, materialRows, readMaterials, materialSummary, materialPager,
  findFile, setFileSelection, selectionList,
} from "./library.js";

const root = document.querySelector("#root");
restoreAppearance(document.documentElement);
const brandName = String(root?.dataset.brandName || "nbco").trim() || "nbco";
const brandMark = brandName.toLowerCase() === "nbco" ? "" : Array.from(brandName)[0]?.toUpperCase();
// Normal browsers and private networks should not depend on telegram.org.
async function getTelegramWebApp() {
  if (window.Telegram?.WebApp) return window.Telegram.WebApp;
  if (!/(?:^|[#?&])tgWebApp(?:Data|Version|Platform)=/.test(location.hash + location.search) &&
      !window.TelegramWebviewProxy && !window.TelegramWebviewProxyProto && window.parent === window) return null;
  await new Promise(resolve => {
    const script = document.createElement("script");
    const timer = setTimeout(resolve, 4000);
    script.onload = script.onerror = () => { clearTimeout(timer); resolve(); };
    script.src = "https://telegram.org/js/telegram-web-app.js";
    document.head.append(script);
  });
  return window.Telegram?.WebApp;
}
const telegramWebApp = await getTelegramWebApp();
const tg = telegramWebApp && String(telegramWebApp.initData || "").trim() ? telegramWebApp : null;
const initialURLParams = new URLSearchParams(window.location.search);
const requestedView = initialURLParams.get("view");
const requestedWorkspacePage = normalizeWorkspacePage(initialURLParams.get("workspace_page"));
const knownViews = new Set(["command", "files", "tasks", "people", "schedules", "expenses", "workers", "learning", "workspace", "model", "ops", "chat"]);

function createState() {
  return {
    me: null,
    route: knownViews.has(requestedView) ? requestedView : "command",
    workspacePage: requestedWorkspacePage,
    workspacePages: null,
    homeMode: "chat",
    loading: false,
    notice: "",
    files: [],
    fileIntakes: [],
    materialPage: null,
    selectedFiles: new Map(),
    directory: { files: newDirectory(), people: newDirectory() },
    materialDraft: { instruction: "", title: "整理公司资料", worker: "" },
    board: newTaskBoard(),
    followups: null,
    taskDrafts: new Map(),
    uploads: null,
    relatedTask: null,
    boardMessage: "",
    workflowPending: false,
    workflowRetries: new Map(),
    logsOpen: false,
    collapsed: false,
    homeDraft: "",
    chatDraft: "",
    chatScope: null,
    assistantPanel: null,
    assistantDrafts: new Map(),
    logVersion: 0,
    currentModel: "",
    modelObservation: null,
    testingModel: false,
    savingModel: false,
    controller: new AbortController(),
    session: new AbortController(),
    workerRuns: [],
    workerRunHistory: [],
    schedules: [],
    expenses: newExpenses(),
    schedulePage: scheduleFilter(),
    scheduleZone: "",
    scheduleMessage: "",
    workers: [],
    workersLoaded: false,
    workerRoutes: null,
    workerFiles: [],
    users: [],
    learningTab: "practices",
    practices: { status: "", offset: 0, items: [], more: false },
    learning: { candidates: [], asset_usage_30d: {}, asset_effectiveness_30d: [] },
    evals: { cases: [], runs: [], stats: {} },
    capabilities: [],
    decisions: [],
    approvals: [],
    actionTurns: [],
    ops: null,
    ai: null,
    selected: null,
    logs: [],
    actionResult: "",
    actionOK: true,
    search: null,
  };
}

let state = createState();

const storage = sessionTokenStore();
let useAccessToken = !tg;
let ihtmlWorkspace = null;
let ihtmlMountOwner = { chatOnly: false, userID: "" };
let assistantDisplay = { userID: "", messages: [] };
let ihtmlTicket = { userID: "", token: "", expiresAt: 0 };
let ihtmlTicketPromise = { userID: "", value: null };
let ihtmlMountGeneration = 0;

function finitePixels(value) {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? number : 0;
}

function syncViewportMetrics() {
  const visualHeight = finitePixels(window.visualViewport?.height);
  const windowHeight = finitePixels(window.innerHeight);
  const telegramHeight = finitePixels(tg?.viewportHeight);
  const currentHeight = telegramHeight || visualHeight || windowHeight;
  const stableHeight = finitePixels(tg?.viewportStableHeight) || currentHeight;
  if (currentHeight) document.documentElement.style.setProperty("--app-viewport-height", `${currentHeight}px`);
  if (stableHeight) document.documentElement.style.setProperty("--app-stable-viewport-height", `${stableHeight}px`);

  if (!tg) return;
  const safe = tg.safeAreaInset || {};
  const contentSafe = tg.contentSafeAreaInset || {};
  for (const side of ["top", "right", "bottom", "left"]) {
    const inset = Math.max(finitePixels(safe[side]), finitePixels(contentSafe[side]));
    // :root resolves --app-content-height before the body inherits it.
    document.documentElement.style.setProperty(`--app-safe-${side}`, `${inset}px`);
  }
}

syncViewportMetrics();
window.addEventListener("resize", syncViewportMetrics, { passive: true });
window.addEventListener("orientationchange", syncViewportMetrics, { passive: true });
window.visualViewport?.addEventListener("resize", syncViewportMetrics, { passive: true });

if (tg) {
  document.body.classList.add("tg-mini");
  for (const event of ["viewportChanged", "safeAreaChanged", "contentSafeAreaChanged"]) {
    tg.onEvent(event, syncViewportMetrics);
  }
  tg.ready();
  tg.expand();
  syncViewportMetrics();
}

function esc(value) {
  return String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#39;");
}

function fmtTime(value) {
  if (!value) return "";
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return "";
  const year = d.getFullYear() === new Date().getFullYear() ? "" : `${d.getFullYear()}-`;
  return `${year}${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")} ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

function fmtClock() {
  const d = new Date();
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}:${String(d.getSeconds()).padStart(2, "0")}`;
}

function fmtBytes(n) {
  n = Number(n || 0);
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(1)} GB`;
}

function syncBrowserLocation() {
  const next = new URL(window.location.href);
  next.searchParams.set("view", state.route);
  next.searchParams.delete("followups");
  for(const key of ["expense","month","scope","focus","material","item"])next.searchParams.delete(key);
  if (state.route === "workspace" && state.workspacePage) {
    next.searchParams.set("workspace_page", state.workspacePage);
  } else {
    next.searchParams.delete("workspace_page");
  }
  if (state.route === "tasks" && state.board.exact) next.searchParams.set("task", state.board.exact);
  else next.searchParams.delete("task");
  for (const key of ["project_id", "assignee_id"]) {
    const id = state.route === "tasks" && state.board.scope?.ids[key];
    if (id) next.searchParams.set(key, id);
    else next.searchParams.delete(key);
  }
  const one = state.route === "schedules" && state.schedulePage.query.match(/^#([1-9][0-9]*)$/);
  if (one) next.searchParams.set("schedule", one[1]);
  else next.searchParams.delete("schedule");
  window.history.replaceState(window.history.state, "", next);
}

function truncate(value, max) {
  const s = String(value || "");
  return s.length > max ? s.slice(0, max - 1) + "…" : s;
}

function icon(name) {
  return `<i class="ti" aria-hidden="true"><svg focusable="false"><use href="${root.dataset.assets || "/assets/"}icons.svg#${name}"></use></svg></i>`;
}

function addLog(source, level, message, status = "", duration = "") {
  state.logs.unshift({ time: fmtClock(), source, level, message, status, duration });
  state.logs = state.logs.slice(0, 80);
  renderLogsOnly();
}

async function api(path, opts = {}) {
  const owner = state;
  const started = performance.now();
  const { quiet, signal: requestSignal, ...request } = opts;
  const headers = { ...(request.headers || {}) };
  const method = String(opts.method || "GET").toUpperCase();
  if (tg && !useAccessToken) headers["X-Telegram-Init-Data"] = tg.initData;
  else headers.Authorization = "Bearer " + storage.token;
  const read = method === "GET" || method === "HEAD";
  // A session-level inbox wait survives route transitions and stops on sign-out.
  const signal = requestSignal || (read ? owner.controller.signal : owner.session.signal);
  const log = (level, status) => {
    const duration = `${Math.max(1, Math.round(performance.now() - started))}ms`;
    addLog("http", level, `${method} ${path.split("?")[0]}`, String(status || ""), duration);
  };
  try {
    const { data, status } = await requestJSON(path, { ...request, headers, signal });
    if (owner !== state || signal.aborted) throw new DOMException("页面已切换", "AbortError");
    if (!quiet) log("INFO", status);
    return data;
  } catch (err) {
    if (owner === state && !signal.aborted) {
      log("WARN", err.status);
      if (err.status === 401) leaveSession(err.message);
    }
    throw err;
  }
}

function leaveSession(message = "") {
  state.session.abort();
  state.controller.abort();
  disposeIHTMLWorkspace();
  state = createState();
  storage.token = "";
  useAccessToken = !tg;
  renderLogin(message);
}

function renderLogin(error = "") {
  document.title = `登录 · ${brandName}`;
  disposeIHTMLWorkspace();
  resetIHTMLAuth();
  const signal = state.session.signal;
  void mountLogin(root, {
    brand: brandName, mark: brandMark, telegram: !!tg, error, signal, esc, icon, onLogin: enter,
  });
}

function navItems() {
  return pagesFor(state.me?.is_superadmin, canStartWorkflow(), state.me?.is_worker);
}

function renderApp(question) {
  // A refresh of the underlying form must not interrupt an open conversation.
  if (!state.assistantPanel) disposeIHTMLWorkspace();
  if (!state.me) {
    renderLogin();
    return;
  }
  root.innerHTML = shellMarkup();
  const title = root.querySelector(".topbar h1")?.textContent || "首页";
  document.title = `${title} · ${brandName}`;
  renderContent(question);
  renderInspector();
  renderLogsOnly();
}

function shellMarkup() {
  return renderShell(state, navItems(), {
    esc, icon, brand: brandName, mark: brandMark, telegram: !!tg,
    indicator: modelIndicator(state), model: shortModel(state.currentModel),
    workers: workerCount(), unread: unreadLabel(state.me.unread_notifications),
    canCreate: canUseTool("assign_task"), solid: document.documentElement.hasAttribute("data-solid"),
    prism: document.documentElement.hasAttribute("data-prism"),
  });
}

function shortModel(model) {
  if (!model) return "未设置";
  return model.length > 24 ? model.slice(0, 23) + "…" : model;
}

function renderContent(question) {
  const el = document.querySelector("#content");
  if (!el) return;
  if (state.loading && (state.route !== "command" || state.search)) {
    el.innerHTML = `<div class="surface"><div class="empty">加载中…</div></div>`;
    return;
  }
	if (state.search?.query) {
		el.innerHTML = renderSearchResults();
		if (state.notice) {
			el.insertAdjacentHTML("afterbegin", `<div class="result bad page-notice">${esc(state.notice)}</div>`);
		}
		return;
	}
  switch (state.route) {
  case "files":
    el.innerHTML = renderFilesRoute();
    break;
  case "tasks":
    el.innerHTML = renderTasksRoute();
    break;
  case "schedules":
    el.innerHTML = scheduleSection(state, renderScheduleRows(state.schedules), { esc, icon });
    break;
  case "expenses":
    mountExpenses(el, state.expenses, {
      me: state.me, signal: state.controller.signal, esc, icon, api, invoke: invokeTool,
      reload: () => loadRoute("expenses"), downloadFile, downloadResource,
    });
    break;
  case "workers":
    el.innerHTML = renderWorkersRoute();
    break;
	case "people":
		el.innerHTML = renderPeopleRoute();
		break;
	case "learning":
		el.innerHTML = renderLearningRoute();
		break;
  case "model":
    el.innerHTML = renderModelRoute();
    break;
  case "ops":
    el.innerHTML = renderOpsRoute();
    break;
  case "workspace":
    el.innerHTML = renderWorkspaceRoute();
    scheduleIHTMLWorkspaceMount();
    break;
  case "chat":
    el.innerHTML = renderChatRoute();
    void refreshPages(state, getIHTMLTicket, { esc, icon });
    scheduleIHTMLWorkspaceMount(question);
    break;
  default:
    el.innerHTML = renderCommandRoute();
    bindComposer(el.querySelector(".welcome"), state, icon);
    void refreshPages(state, getIHTMLTicket, { esc, icon });
    if (!state.loading) renderHomeDetails(el);
    const onToday = mountWaits(el.querySelector("[data-waits]"),state.controller.signal,{esc,fmtTime,api,open:id=>loadRoute("tasks",{taskID:id})});
    mountToday(el.querySelector("[data-today]"),state,{esc,icon,fmtTime,api,invoke:invokeTool,open:openDayItem,onToday});
    break;
  }
  if (state.route === "ops" || state.route === "learning") labelTables(el);
  if (state.notice) {
    el.insertAdjacentHTML("afterbegin", `<div class="result bad page-notice">${esc(state.notice)}</div>`);
  }
}

function directoryUI() {
  return { esc, fmtTime, fmtBytes, statusPill, typeLabel, materialStatusPill, icon };
}

function renderSearchResults() {
  const { query, resources = [], users = [] } = state.search;
  const ui = directoryUI();
  return `<section class="surface section">
    <div class="section-head"><h2>搜索 “${esc(query)}”</h2><span class="count">${resources.length}</span><span class="spacer"></span>
      <button class="btn" data-action="clear-search">${icon("x")}清除</button>
    </div>${resourceRows(resources, ui)}
    </section><section class="surface section">
    <div class="section-head"><h2>成员</h2><span class="count">${users.length}</span></div>${memberRows(users, ui)}
    </section>`;
}

function analysisActions() {
  return `<button class="btn" data-action="start-material-from-selection" ${state.selectedFiles.size ? "" : "disabled"}>
    ${icon("send")}配置分析 <span data-selection-count>${state.selectedFiles.size}</span></button>
    <button class="btn subtle" data-action="clear-analysis" ${state.selectedFiles.size ? "" : "hidden"}>清空选择</button>`;
}

function openDayItem(item) {
  switch (item.kind) {
  case "task": return loadRoute("tasks",{taskID:item.id});
  case "followup": return loadRoute("tasks",{followups:true,focus:item.id});
  case "expense":
    Object.assign(state.expenses,{open:item.id,month:item.month,team:!!item.team});
    return loadRoute("expenses");
  case "custom": return openDayEntry(item,state,{api,esc,fmtTime,invoke:invokeTool});
  case "material": return openDayMaterial(item.id,state,{api,esc,fmtTime,invoke:invokeTool,downloadFile,
      canSelect:canStartWorkflow()&&!state.workflowPending,
      select(files) {
        changeSelection(files,true);
        state.selected={kind:"file",id:files[0].id};
        renderInspector();
        revealInspector();
        document.querySelector("#materialInstruction")?.focus();
      },
      done:()=>loadRoute("command")});
  }
}

function renderCommandRoute() {
  return `<div class="home">
    ${greeting(state.me.name, state.homeDraft, { esc, icon })}
    <div class="home-columns">
      <div class="home-feed">
        ${state.me.is_worker ? "" : '<section class="surface section day-panel" data-today><div class="section-head"><h2>今日待办</h2><span role="status">正在读取…</span></div></section>'}
        ${state.me.is_superadmin && !state.me.is_worker ? '<section class="surface section day-panel" data-waits hidden></section>' : ""}
        <div data-home-main></div>
      </div>
      <aside class="home-side">
        <section class="page-shelf">${shelf(state, { esc, icon })}</section>
        <div data-home-side></div>
      </aside>
    </div>
  </div>`;
}

function boardSummary() {
  const counts = state.board.page?.counts;
  return counts ? `在办 ${Number(counts.all)}${counts.overdue ? ` · 逾期 ${Number(counts.overdue)}` : ""}` : "";
}

// Let the goal, private inbox and pages open before heavier operational reads.
// Never rebuild the text area (including an active IME composition) on completion.
function renderHomeDetails(el) {
  const pendingMaterials = state.materialPage?.total;
  const workerRuns = state.me?.is_superadmin ? state.workerRuns : [];
  const activeSchedules = (state.schedules || []).filter(s => s.status === "active");
  const approvals = state.approvals || [];
  const riskCount = state.me?.is_superadmin && approvals.length ? approvals.length + (state.moreApprovals ? "+" : "") : 0;
  const decisions = state.decisions;
  const exceptions = productExceptionRows();
  const exceptionCount = exceptions.length;
  const evidence = state.ops?.recent_evidence || [];
  const summary = [
    ["folder-up", state.me.is_superadmin ? "全公司待处理材料" : "我的待处理材料", pendingMaterials == null ? "—" : `${pendingMaterials} 组`, "files"],
    ["bell", "未读通知", state.me.unread_notifications ?? 0, ""],
  ];
  if (state.me?.is_superadmin) {
    summary.push(["activity", "异常类别", state.ops ? exceptionCount : "—", "ops"]);
    summary.push(["robot", "执行队列", workerRuns.length + (state.moreWorkerRuns ? "+" : ""), "tasks"]);
  }
  el.querySelector("[data-home-main]").innerHTML = `
        ${riskCount ? queueSection("待确认高风险操作", riskCount, renderRiskRows(approvals)) : ""}
        ${pendingMaterials ? materialQueue(true) : ""}
        <details class="home-fold" ${state.me.is_worker || state.boardMessage || !state.board.page ? "open" : ""}>
          <summary>任务看板 <span data-home-totals>${boardSummary()}</span>${icon("chevron-down")}</summary>
          ${boardSection()}
        </details>
        ${decisions.length ? `<details class="surface section decision-list">
          <summary>我的待决策<span class="spacer"></span><span>${decisions.length}${state.moreDecisions ? "+" : ""} 项</span>${icon("chevron-down")}</summary>
          ${decisions.map(item => item.RefType === "task" && item.RefID ?
            `<button class="task-line" data-select-kind="task" data-id="${item.RefID}" aria-controls="inspector">
              <span class="task-main"><span class="task-title">${esc(item.Title)}</span>
              <span class="task-caption">${esc(item.Detail)}</span></span>
              <span class="task-caption">#${item.RefID}</span>${icon("chevron-right")}</button>` :
            `<div class="result">${esc(item.Title)} · ${esc(item.Detail)}</div>`).join("")}
        </details>` : ""}
        ${exceptionCount ? queueSection("运营异常", exceptionCount, renderProductExceptions(exceptions),
          `<button class="btn" data-route="ops">${icon("activity")}查看运维</button>`) : ""}
        ${workerRuns.length ? queueSection("执行队列", workerRuns.length + (state.moreWorkerRuns ? "+" : ""), renderWorkerRunRows(workerRuns.slice(0, 12)), workerRuns.length > 12 ? '<button class="btn" data-route="tasks">查看更多</button>' : "") : ""}
        ${evidence.length ? `<details class="home-fold"><summary>近期工作记录 <span>${evidence.length} 条</span>${icon("chevron-down")}</summary>
          <div class="surface">${renderWorkEvidenceRows()}</div></details>` : ""}`;
  el.querySelector("[data-home-side]").innerHTML = `
        ${scheduleOverview(activeSchedules)}
        ${shortcuts(canUseTool("invite_employee"), icon)}
        <section class="home-overview"><h2>工作概览</h2>
          ${summary.map(([ico, label, value, route]) =>
            `<button ${route ? `data-route="${route}"` : 'data-action="open-inbox"'}>${icon(ico)}${label}
              <b ${route === "files" ? "data-material-count" : route ? "" : "data-unread"}>${esc(value)}</b>${icon("chevron-right")}</button>`).join("")}
          ${state.me.can_review_programs || state.me.has_connections ?
            `<button data-extensions>${icon("tools")}工具与连接<b></b>${icon("chevron-right")}</button>` : ""}
        </section>`;
  el.querySelector("[data-extensions]")?.addEventListener("click", () =>
    openExtensions({ me: state.me, signal: state.controller.signal, esc, fmtTime, api }));
}

function metric(ico, label, value, note) {
  return `
    <div class="metric">
      <div class="metric-label">${icon(ico)}${esc(label)}</div>
      <div class="metric-value">${esc(value)}</div>
      <div class="metric-note">${esc(note)}</div>
    </div>`;
}

function queueSection(title, count, rows, actions) {
  return `
    <section class="surface section">
      <div class="section-head">
        <h2>${esc(title)}</h2>
        <span class="count">${count}</span>
        <span class="spacer"></span>
        <div class="toolbar">${actions || ""}</div>
      </div>
      ${rows}
    </section>`;
}

function productExceptionRows() {
  const health = state.ops?.product_health || {};
  const evals = state.ops?.evals || {};
  return [
    ["对话执行失败", health.conversation_failures_24h, "近24小时", "conversation"],
    ["动作工具失败", health.action_failures_24h, "近24小时", "action"],
    ["底层工具错误", health.tool_failures_24h, "近24小时", "tool"],
    ["定时投递失败", health.delivery_failures_24h, "近24小时", "schedule"],
    ["外部通知失败", health.notification_failures_24h, "近24小时", "notification"],
    ["外部通知结果不确定", health.notification_uncertain, "当前", "notification"],
    ["渠道直达动作失败", health.external_action_failures_24h, "近24小时", "transport"],
    ["渠道直达动作中断", health.external_action_uncertain, "当前", "transport"],
    ["领域事件投递失败", health.domain_outbox_failures_24h, "近24小时", "outbox"],
    ["领域事件投递积压", health.domain_outbox_backlog, "当前", "outbox"],
    ["Telegram 入站失败", health.telegram_inbound_failures_24h, "近24小时", "telegram"],
    ["Telegram 入站积压", health.telegram_inbound_backlog, "当前", "telegram"],
    ["Telegram 分片失败", health.telegram_delivery_failures_24h, "近24小时", "telegram"],
    ["Telegram 分片不确定", health.telegram_delivery_uncertain, "当前", "telegram"],
    ["Worker 模型调用失败", health.worker_llm_failures_24h, "近24小时", "worker"],
    ["Worker 模型调用不确定", health.worker_llm_uncertain, "当前", "worker"],
    ["Worker 待补充", health.worker_needs_input, "当前", "worker"],
    ["Worker 等待重试", health.worker_retrying, "当前", "worker"],
    ["学习候选冲突", health.learning_conflicts, "当前", "learning"],
    ["模型评测未通过", evals.failing_cases, "最近一次", "eval"],
  ].filter(row => Number(row[1] || 0) > 0);
}

function deliveryHealthNote(health = {}) {
  const blocked = Number(health.telegram_blocked_notifications_24h || 0);
  const recipients = Number(health.telegram_blocked_recipients_24h || 0);
  const skipped = Number(health.telegram_skipped_reminders_24h || 0);
  const notes = [];
  if (blocked > 0) notes.push(`近 24 小时有 ${blocked} 次通知因 Telegram 机器人被屏蔽而失败，涉及 ${recipients} 位接收人。`);
  if (skipped > 0) notes.push(`近 24 小时已跳过 ${skipped} 次被屏蔽的可选周期提醒。解除屏蔽后只恢复后续提醒。`);
  if ([health.delivery_failures_24h, health.notification_failures_24h, health.telegram_delivery_failures_24h]
    .filter(n => n > 0).length > 1) notes.push("同一次投递可能同时计入定时提醒、外部通知和 Telegram 分片，不能将三项相加。");
  return notes.length ? `<p class="form-hint">${esc(notes.join(""))}</p>` : "";
}

function renderProductExceptions(rows) {
  return deliveryHealthNote(state.ops?.product_health) + rows.map(([name, count, window, source]) => `<div class="directory-row">
    <div class="directory-main"><strong>${esc(name)}</strong><span class="task-caption">${esc(window)} · ${esc(source)}</span></div>
    <span class="pill red">${Number(count)}</span></div>`).join("");
}

function taskAnchor(id, text) {
  return `<a class="task-link" data-action="open-task" data-id="${id}" href="?view=tasks&amp;task=${id}">${esc(text || `任务 #${id}`)}</a>`;
}

function renderWorkEvidenceRows() {
  const items = state.ops?.recent_evidence || [];
  return items.map(item => {
    const caption = [item.project_name, item.actor_name, item.kind, fmtTime(item.event_at)].filter(Boolean).join(" · ");
    const body = esc(item.content);
    return `<div class="directory-row">
      <div class="directory-main">
        <strong>${esc(item.title || item.project_name || item.actor_name || "动态")}</strong>
        ${item.content?.length > 160 ? `<details><summary>${esc(truncate(item.content, 100))}</summary>${body}</details>` : body}
        <span class="task-caption">${esc(caption)}</span>
      </div>
      <div class="directory-side">${materialStatusPill(item.status)}${item.task_id ? taskAnchor(item.task_id) : ""}</div>
    </div>`;
  }).join("");
}

function materialStatusPill(status) {
  const [tone, label] = materialAppearance(status);
  return `<span class="pill ${tone}">${esc(label)}</span>`;
}

function queueRow(kind, id, title, caption, badge, time) {
  const active = state.selected?.kind === kind && Number(state.selected.id) === id;
  return `<button class="task-line queue-row" data-select-kind="${kind}" data-id="${id}" aria-pressed="${active}" aria-controls="inspector">
    <span class="task-main"><span class="task-title">${esc(title)}</span>
      <span class="task-caption">${esc(caption.filter(Boolean).join(" · "))}</span></span>
    <span class="task-state">${badge}<span class="task-time">${esc(time)}</span></span>
    ${icon("chevron-right")}
  </button>`;
}

function renderWorkerRunRows(runs) {
  return runs.map(run => queueRow("workerRun", run.id, run.title || `执行 #${run.id}`,
    [`执行 #${run.id}`, run.worker_name || `AI 员工 #${run.worker_id}`, run.task_id ? `任务 #${run.task_id}` : "独立执行",
      run.failures ? `失败 ${run.failures} 次` : ""], statusPill(run.dispatch_paused ? "dispatch_paused" : run.status), fmtAge(run.updated_at))).join("");
}

function scheduleStatus(s) {
  if (s.status === "done") return '<span class="pill green">已结束</span>';
  if (s.status === "active") return '<span class="pill blue">已启用</span>';
  return statusPill(s.status);
}

function scheduleOverview(items) {
  if (state.route === "command") return agenda(items, state.moreSchedules, { icon, esc, fmtTime, scheduleTitle });
  if (!items.length) return "";
  const section = queueSection("提醒与自动化", items.length + (state.moreSchedules ? "+" : ""), renderScheduleRows(items.slice(0, 8)),
    `<button class="btn" data-route="schedules">管理提醒 ${icon("arrow-right")}</button>`);
  return `<div id="schedule-overview">${section}</div>`;
}

function renderScheduleRows(items) {
  return items.map(s => queueRow("schedule", s.id, scheduleTitle(s),
    [`#${s.id}`, scheduleTarget(s), frequency(s, state.scheduleZone), s.mode === "ai" ? "AI 处理" : "",
      s.recipient_policy === "mandatory" ? "强制接收" : s.targets_viewer && !s.delivery_enabled ? "已退订" : ""],
    scheduleStatus(s), s.status === "active" ? `本地 ${fmtTime(s.fire_at)}` : fmtTime(s.last_fired))).join("");
}

function renderRiskRows(approvals) {
  if (!state.me?.is_superadmin) return "";
  return approvals.map(a => `<div class="directory-row">
    <div class="directory-main"><strong>${esc(a.tool)}</strong>
      <span class="task-caption">#${esc(a.id)} · ${esc(a.user_name || a.user_id)} · 会话 ${esc(a.session_id || "未知")}</span>
    </div>
    <div class="directory-side"><span class="pill red">待确认</span><span class="task-time">${fmtTime(a.expires_at)} 过期</span></div>
  </div>`).join("");
}

function materialQueue(open) {
  const page = state.materialPage;
  if (!page) return "";
  const { title, summary } = materialSummary(page);
  const files = state.route === "files";
  const allow = canStartWorkflow();
  const selectable = allow && page.rows.some(item => ownMaterial(item, state.me.id));
  const toggle = files && page.visibility === "company";
  return `<details data-material-queue class="home-fold material-queue${files ? " surface" : ""}" ${open ? "open" : ""}>
    <summary>${title}<span>${esc(summary)}</span>${icon("chevron-down")}</summary>
    <div class="toolbar">
      ${toggle ? `<button type="button" class="btn" data-action="material-scope">${page.mine ? "查看全公司" : "只看我的"}</button>` : ""}
      ${selectable ? `<button type="button" class="btn" data-action="batch-select-files">${icon("checks")}选中本页我的材料</button>` : ""}
      ${allow && (selectable || state.selectedFiles.size) ? analysisActions() : ""}
      ${files ? "" : `<button class="btn" data-route="files">文件中心 ${icon("arrow-right")}</button>`}
    </div>
    ${page.total ? materialRows(state, allow, directoryUI()) : '<div role="status" class="empty">当前范围没有待处理材料。</div>'}
    ${materialPager(page)}
  </details>`;
}

// Only replace the queue. Do not discard an in-progress upload, IME input,
// assistant draft or board selection when the user moves to another page.
async function changeMaterialPage(button) {
  const el = button.closest("[data-material-queue]");
  const { controller, materialPage } = state;
  if (!el || el.inert || !materialPage || state.workflowPending || state.uploads?.pending) return;
  const toggle = button.dataset.action === "material-scope";
  el.inert = true;
  el.setAttribute("aria-busy", "true");
  try {
    const page = await readMaterials(api, Number(button.dataset.offset || 0), toggle ? !materialPage.mine : materialPage.mine);
    if (controller.signal.aborted || !el.isConnected) return;
    state.materialPage = page;
    el.outerHTML = materialQueue(true);
    const summary = root.querySelector("[data-material-queue] summary");
    summary?.focus({ preventScroll: true });
    if (summary?.getBoundingClientRect().top < 0) summary.scrollIntoView({ block: "start" });
    const count = root.querySelector("[data-material-count]");
    if (count) count.textContent = `${page.total} 组`;
  } catch (err) {
    if (controller.signal.aborted) return;
    el.querySelector("[role=alert]")?.remove();
    el.insertAdjacentHTML("beforeend", `<div class="result bad" role="alert">${esc(err.message)}</div>`);
  } finally {
    el.inert = false;
    el.removeAttribute("aria-busy");
  }
}

function renderFilesRoute() {
  const page = state.directory.files;
  const resume = state.uploads?.items.some(item => item.id);
  const batch = state.uploads?.items.length;
  return `${materialQueue(false)}<section class="surface section file-library">
    <div class="section-head"><h2>我的文件</h2></div>
    <div class="upload-box">
      <label class="file-picker drop-zone">
        ${icon("folder-up")}
        <span>
          <strong>选择文件<span class="drag-copy">，或拖到这里</span></strong>
          <small>支持一次选择多个文件，上传后进入待处理材料。</small>
        </span>
        <input id="fileInput" aria-label="选择上传文件" type="file" multiple ${state.uploads?.pending ? "disabled" : ""}>
      </label>
      <div class="upload-actions">
        <div id="upload-selection">${fileSummary(state.uploads, esc, fmtBytes, "clear-upload")}</div>
        <button class="btn primary" data-action="upload-files" ${batch ? "" : "hidden"} ${state.uploads?.pending ? "disabled" : ""}>${icon("upload")}${resume ? "继续上传" : "确认上传"}</button>
      </div>
      <div id="upload-feedback" role="status" class="result ${state.actionResult ? (state.actionOK ? "ok" : "bad") : ""}">${esc(state.actionResult)}</div>
    </div>
    ${renderFailedFileIntakes()}
    ${directorySearch("files", page, esc)}
    ${canStartWorkflow() && (state.files.length || state.selectedFiles.size) ? `<div class="toolbar library-actions">${analysisActions()}</div>` : ""}
    ${fileRows(state, canStartWorkflow(), directoryUI())}
    ${directoryPager(page, state.files.length)}
  </section>`;
}

function renderFailedFileIntakes() {
  if (!state.fileIntakes.length) return "";
  return `<div class="result bad"><strong>未进入文件库</strong><br>${state.fileIntakes.slice(0, 8).map(x =>
    `${esc(x.original_name)}（${fmtBytes(x.size_bytes)}）：${esc(x.error_message || x.status)}`
  ).join("<br>")}</div>`;
}

function boardUI() {
  return { esc, fmtTime, icon, statusPill, followups: state.followups,
    canCreate: canUseTool("assign_task"), canInvite: canUseTool("invite_employee") };
}

function startTask(followup) {
  const signal = state.controller.signal;
  const dialog = composeTask({
    api, invoke: invokeTool, signal, userID: state.me.id, followup,
    onSuccess: task => {
      const message = task.result || (task.created ? "任务已创建。" : "已合并到现有任务。");
      setResult(message);
      return loadRoute("tasks", { taskID: task.id, message });
    },
  });
  if (followup) dialog.addEventListener("close", () => {
    if (!signal.aborted) showFollowups();
  }, { once: true });
}

function showFollowups(focus) {
  openFollowups({ focus, invoke: canUseTool("inspect_followups") ? invokeTool : null,
    owner: state, api, ui: boardUI(), startTask,
    openTask: taskID => loadRoute("tasks", { taskID }),
  });
}

function boardHTML() {
  return (state.boardMessage ? `<div role="status" class="result ${state.actionOK ? "ok" : "bad"}">${esc(state.boardMessage)}</div>` : "") +
    renderTaskBoard(state.board, state.route === "command", state.selected, boardUI());
}

function syncWorkerQueue(tasks) {
  if (!state.workerRuns.length) return;
  for (const { execution: run } of tasks) {
    if (!run) continue;
    const index = state.workerRuns.findIndex(item => item.id === run.id);
    const queued = state.workerRuns[index];
    if (!queued || Date.parse(queued.updated_at) > Date.parse(run.updated_at)) continue;
    // Omitted booleans and optional fields must clear on resume or recovery.
    state.workerRuns[index] = run;
    const row = document.querySelector(`[data-select-kind="workerRun"][data-id="${run.id}"]`);
    if (row) row.querySelector(".task-state").innerHTML =
      statusPill(run.dispatch_paused ? "dispatch_paused" : run.status) + `<span class="task-time">${esc(fmtAge(run.updated_at))}</span>`;
  }
}

function renderLiveBoard(previous) {
  syncWorkerQueue(state.board.page.tasks);
  const totals = document.querySelector("[data-home-totals]");
  if (totals) totals.textContent = boardSummary();
  const section = document.querySelector("#task-board");
  const rows = section?.querySelector("#board-results");
  if (!rows) return;
  const id = state.selected?.kind === "task" ? Number(state.selected.id) : null;
  const before = previous?.tasks.find(task => task.id === id);
  const after = state.board.page.tasks.find(task => task.id === id);
  if (before && before.revision !== after?.revision) {
    state.boardMessage = "";
    section.querySelector(":scope > .result")?.remove();
    state.relatedTask = null;
  }
  if (!state.selected) {
    ensureSelection();
    renderInspector();
  } else if (before && JSON.stringify(before) !== JSON.stringify(after)) {
    refreshTaskDetail(id, after);
  }
  // Leave the live search form in place, including any composition in progress.
  const focus = rows.contains(document.activeElement) ? document.activeElement.dataset : null;
  section.querySelector(".board-asof").textContent = `${fmtTime(state.board.page.as_of)} 更新`;
  rows.innerHTML = renderTaskRows(state.board, state.route === "command", state.selected, boardUI());
  if (focus) {
    const key = ["boardFilter", "boardOffset", "id", "action"].find(k => focus[k]);
    const target = key && [...rows.querySelectorAll("button")].find(button => button.dataset[key] === focus[key] && !button.disabled);
    if (target?.getClientRects().length) target.focus({ preventScroll: true });
    else focusBoardFilter(rows);
  }
}

function refreshTaskDetail(id, after) {
  const inspector = document.querySelector("#inspector");
  const panel = inspector.querySelector(".task-actions");
  const draft = state.taskDrafts.get(id);
  const editing = panel && (panel.contains(document.activeElement) || draft?.files?.items.length ||
    Object.values(draft?.values || {}).some(Boolean));
  const open = `<button type="button" class="btn" data-action="refresh-task" data-id="${id}">查看最新任务</button>`;
  if (editing) {
    const stale = Number(panel.dataset.revision) !== after?.revision;
    const zone = inspector.querySelector("[data-dispatch-zone]");
    if (zone) zone.innerHTML = stale ? "" : dispatchHTML(after, esc);
    const label = inspector.querySelector("[data-run-state]");
    if (!stale && label && after.execution) label.innerHTML = executionLabel(after.execution);
    panel.querySelector("[data-task-change]")?.remove();
    if (stale) {
      for (const button of panel.querySelectorAll("button[data-revision]")) button.disabled = true;
    }
    panel.insertAdjacentHTML("afterbegin", `<div data-task-change role="status" class="result">任务已有更新，已保留当前草稿。${stale ? "请核对最新状态后再操作。" : ""} ${open}</div>`);
  } else if (after) {
    renderInspector();
  } else {
    state.selected = null;
    inspector.innerHTML = inspectorFrame("任务详情", "checkbox",
      `<div class="result" role="status">任务 #${id} 已离开当前列表。${open}</div>`);
  }
}

function boardSection() {
  return `<section class="surface section task-board" id="task-board" aria-label="任务看板">${boardHTML()}</section>`;
}

function renderTasksRoute() {
  const admin = state.me?.is_superadmin;
  if (state.board.scope || state.board.exact) return boardSection();
  return `${boardSection()}
    ${admin && state.workerRuns.length ? queueSection("Worker 执行队列", state.workerRuns.length + (state.moreWorkerRuns ? "+" : ""), renderWorkerRunRows(state.workerRuns)) : ""}
    ${state.schedules.length ? scheduleOverview(state.schedules) : ""}
    ${admin && state.workerRunHistory.length ? `<details class="worker-history"><summary>Worker 执行历史（${state.workerRunHistory.length}${state.moreWorkerRunHistory ? "+" : ""}）</summary>
      <div class="surface">${renderWorkerRunRows(state.workerRunHistory)}</div></details>` : ""}`;
}

function workerCount() {
  if (!state.workersLoaded) return "AI 员工 —";
  const enabled = state.workers.filter(w => w.status !== "disabled");
  return `AI 员工 ${enabled.filter(w => workerSummary(w).active).length}/${enabled.length}`;
}

function workerStatus(worker) {
  const { active, connection, needsAttention } = workerSummary(worker);
  const color = needsAttention ? " amber" : active ? " green" : "";
  return `<span class="pill${color}">${connection}</span>`;
}

function renderWorkersRoute() {
  if (!state.me?.is_superadmin && !canStartWorkflow()) return `<div class="surface"><div class="empty">需要 AI 员工管理权限。</div></div>`;
  const setup = canUseTool("create_worker") ? `<section class="surface setup-panel">
    <div class="inline-actions"><h2>${icon("robot")}接入与配置</h2>
      ${state.me.is_superadmin ? '<button class="btn subtle" data-route="model">模型设置</button>' : ""}
    </div>
    <div data-worker-routes>${workerRoutes(state.workerRoutes, esc)}</div>
    <div class="inline-actions"><button class="btn primary" data-action="draft-worker">${icon("messages")}去对话创建</button>
    <details><summary>下载、绑定或更新工作机</summary>
      ${workerDownloads(state.workerFiles, state.me.is_superadmin)}
      <p>在工作机上核对来源和 SHA-256，将客户端改名为 <code>nbco-worker</code>，Windows 保留 <code>.exe</code>。macOS 和 Linux 需执行 <code>chmod +x nbco-worker</code>。</p>
      <p>更新时等当前任务结束，停止旧客户端，保留配置和工作目录，替换程序后运行 <code>./nbco-worker --version</code> 和 <code>./nbco-worker doctor</code>，再按原方式启动。无需重新绑定。</p>
      <p>首次接入时，在对话中给员工起名并确认创建。回到这里，点开对应的员工，选择「查看绑定码」。每台工作机请使用独立账号。</p>
      <p>在下载目录运行下方命令。把“服务地址”替换成工作机能访问的中枢地址，保留末尾的短横线。按提示输入绑定码，24 小时内有效，仅可使用一次。</p>
      <pre><code>./nbco-worker bootstrap -install-service=false 服务地址 -</code></pre>
      <p>绑定后先检查配置，通过后再运行工作机。</p>
      <pre><code>./nbco-worker doctor
./nbco-worker run</code></pre>
      <p>绑定前可运行 <code>./nbco-worker engines</code> 检查本机程序。在 <code>bootstrap</code> 后加 <code>-engine codex</code>、<code>-engine claude</code>、<code>-engine dsh</code> 或 <code>-engine builtin</code> 选择执行引擎。默认使用 Claude，未安装时回退到内置智能体。请用独立的低权限账号或隔离环境先试交一份测试文件。</p>
    </details></div>
  </section>` : "";
  return `<div id="worker-list">${workerList()}</div>${setup}`;
}

function workerList() {
  if (!state.workers.length) return canUseTool("create_worker") ? "" : `<div class="surface"><div class="empty">暂无 AI 员工。</div></div>`;
  const summaries = state.workers.map(workerSummary);
  const active = summaries.filter(w => w.active).length;
  const updates = summaries.filter(w => w.upgrade).length;
  return `<section class="surface section">
      <div class="section-head"><h2>AI 员工</h2><span class="count">${state.workers.length}</span>
        <span class="spacer"></span><span class="task-caption">${active} 台活跃</span>
        ${updates ? `<span class="pill amber">${updates} 台上报需更新</span>` : ""}</div>
      ${state.workers.map((w, i) => queueRow("worker", w.id, w.name, summaries[i].caption,
        workerStatus(w), w.last_seen ? fmtTime(w.last_seen) : "")).join("")}
    </section>`;
}

function renderPeopleRoute() {
  const page = state.directory.people;
  const workers = state.users.filter(user => user.is_worker).length;
  return `<section class="surface section people-directory">
    <div class="section-head">
      <h2>团队成员</h2>
      <span class="people-counts">本页 ${state.users.length} 人 · 员工 ${state.users.length - workers} · AI 员工 ${workers}</span>
      <span class="spacer"></span>
      ${canUseTool("invite_employee") ? `<button class="btn primary" data-action="invite-member">${icon("user-plus")}邀请成员</button>` : ""}
    </div>
    ${directorySearch("people", page, esc)}
    ${memberRows(state.users, directoryUI())}
    ${directoryPager(page, state.users.length)}
  </section>`;
}

function renderLearningRoute() {
	if (!state.me?.is_superadmin) return `<div class="surface"><div class="empty">需要超级管理员权限。</div></div>`;
  const tabs = learningTabs(state.learningTab) + (state.actionResult ? `<div role="status" class="section">${actionResult()}</div>` : "");
  if (state.learningTab === "practices") return tabs + practicePanel(state.practices, { esc, fmtTime });
  if (state.learningTab === "candidates") {
    const usage = state.learning?.asset_usage_30d || {};
    return tabs + queueSection("待审核候选", state.learning.candidates?.length || 0, renderLearningCandidates(), "") +
      `<div class="metrics">
        ${metric("filter", "规则注入", Number(usage.injected || 0), "近 30 天")}
        ${metric("route", "技能推荐", Number(usage.candidates || 0), `${Number(usage.loaded || 0)} 次加载`)}
        ${metric("activity", "动作成功", Number(usage.action_succeeded || 0), "近 30 天")}
      </div>` +
      queueSection("对话中的规则与技能", state.learning?.asset_effectiveness_30d?.length || 0, renderAssetEffectiveness(), "");
  }
  return tabs + evalPanel(state.evals,Boolean(state.evaluating),{esc,fmtTime,queueSection});
}

function renderLearningCandidates() {
  return candidateRows(state.learning?.candidates, { esc, fmtTime });
}

function renderAssetEffectiveness() {
	const items = state.learning?.asset_effectiveness_30d || [];
	if (!items.length) return `<div class="empty">近30天还没有规则或 Skill 使用记录。</div>`;
	return `<table class="data-table"><thead><tr><th>资产</th><th>类型</th><th>注入</th><th>候选 / 加载</th><th>动作成功</th><th>部分 / 失败</th><th>最近使用</th></tr></thead>
		<tbody>${items.map(item => `<tr><td class="td-title"><div class="title-strong">#${item.knowledge_id} ${esc(item.title)}</div></td><td>${esc(item.kind)}</td><td>${Number(item.injected || 0)}</td><td>${Number(item.candidates || 0)} / ${Number(item.loaded || 0)}</td><td>${Number(item.action_succeeded || 0)}</td><td>${Number(item.partial || 0)} / ${Number(item.failed || 0)}</td><td>${fmtTime(item.last_used_at)}</td></tr>`).join("")}</tbody></table>`;
}

function renderModelRoute() {
  if (!state.me?.is_superadmin) return `<div class="surface"><div class="empty">需要超级管理员权限。</div></div>`;
  if (!state.ai) return `<div class="surface"><div class="empty">设置暂时不可用。<button class="btn" data-action="refresh">重试</button></div></div>`;
  const ai = state.ai;
  return `<section class="surface section model-current">
    <header>
      ${icon("brain")}
      <div>
        <h2>当前模型 <span class="pill blue">${esc(ai.provider || "AI")}</span></h2>
        <strong>${esc(ai.current_model || "未读取")}</strong>
      </div>
      <button class="btn" type="button" data-action="test-model" aria-describedby="test-model-hint" ${state.testingModel || state.savingModel || !ai.current_model ? "disabled" : ""}>${icon("activity")}测试 API 连接</button>
    </header>
    <dl>
      <div><dt>默认模型</dt><dd>${esc(ai.default_model || "未配置")}</dd></div>
      <div><dt>生效来源</dt><dd>${ai.runtime_model ? "运行时设置" : "配置文件默认值"}</dd></div>
    </dl>
    <p class="form-hint">${esc(privateRouteText(ai.private_chat_policy))}</p>
    <div id="model-report" role="status">${modelReport(state, { esc, fmtTime })}</div>
    <p id="test-model-hint">测试只向当前模型的 API 发送一条短消息，可能产生少量费用。它无法验证 Codex 登录或剩余额度。</p>
  </section>
  <section class="surface model-settings">
    <h2>模型设置</h2>
    ${modelForm()}
  </section>`;
}

function modelOptions(ai, selected, query = "") {
  const models = ai.available_models || ai.loaded_models || [];
  const match = query.trim().toLowerCase();
  const filtered = match ? models.filter(m => m.toLowerCase().includes(match)) : models;
  // Filtering and provider outages must never silently reset a live override.
  const keep = selected && !filtered.includes(selected);
  const options = [`<option value="" ${!selected ? "selected" : ""}>使用默认模型 · ${esc(ai.default_model)}</option>`];
  if (keep) {
    const note = models.includes(selected) ? "已选" : "当前设置，目录中未找到";
    options.push(`<option selected value="${esc(selected)}">${esc(selected)}（${note}）</option>`);
  }
  for (const name of filtered) {
    options.push(`<option value="${esc(name)}" ${name === selected ? "selected" : ""}>${esc(name)}</option>`);
  }
  return { html: options.join(""), count: match ? `匹配 ${filtered.length} / ${models.length}` : `${models.length} 个模型` };
}

function renderOpsRoute() {
  if (!state.me?.is_superadmin) return `<div class="surface"><div class="empty">需要超级管理员权限。</div></div>`;
  const exceptions = productExceptionRows();
	const evals = state.ops?.evals || {};
	return `
		<div class="metrics">
			${metric("message-circle", "群聊工作证据", Number(state.ops?.work_evidence?.observed_messages || 0), "近7天")}
			${metric("folder-up", "待处理材料", Number(state.ops?.materials?.stats?.received || 0) + Number(state.ops?.materials?.stats?.queued || 0) + Number(state.ops?.materials?.stats?.processing || 0) + Number(state.ops?.materials?.stats?.needs_input || 0), `${Number(state.ops?.materials?.stats?.needs_input || 0)} 需补充`)}
      ${metric("alert-triangle", "异常类别", exceptions.length, "当前及近 24 小时")}
			${metric("test-pipe", "评测健康", Number(evals.passing_cases || 0), `${Number(evals.failing_cases || 0)} 未通过`)}
		</div>
    ${exceptions.length ? queueSection("运营异常", exceptions.length, renderProductExceptions(exceptions), "") : deliveryHealthNote(state.ops?.product_health)}
    ${state.actionResult ? `<div role="status" class="section">${actionResult()}</div>` : ""}
    <section class="surface section ops-health">
      <div class="section-head"><h2>运维状态</h2></div>
      ${opsTable()}
    </section>
    <details class="surface section upgrade-section">
      <summary>${icon("rocket")}生产升级 <span class="pill red">高风险</span>${icon("chevron-down")}</summary>
      <div class="inspector-body">${upgradeForm()}</div>
    </details>
		${maintenanceSection()}
		${queueSection("能力成熟度与使用", state.capabilities.length,
      `<div id="capability-results" aria-live="polite">${renderCapabilityRows(state.capabilityQuery)}</div>`,
      `<input class="input" type="search" id="capability-query" aria-controls="capability-results" aria-label="筛选能力" maxlength="120" placeholder="名称、用途或权限" value="${esc(state.capabilityQuery || "")}">`)}`;
}

function maintenanceSection() {
	const lifecycle = state.ops?.maintenance || {};
	const jobs = lifecycle.jobs || [];
	if (lifecycle.error) return `<section class="surface section"><div class="section-head"><h2>数据生命周期</h2><span class="pill red">状态不可用</span></div><div class="empty">${esc(lifecycle.error)}</div></section>`;
	const toolbar = lifecycle.enabled
		? `<button class="btn" data-action="inspect-maintenance">${icon("scan")}仅检查</button>
		   <button class="btn danger" data-action="apply-maintenance">${icon("recycle")}立即维护</button>`
		: `<span class="pill amber">未启用</span>`;
	const rows = jobs.length ? `<table class="data-table"><thead><tr><th>维护项</th><th>数据类别</th><th>状态</th><th>上次结果</th><th>下次运行</th></tr></thead>
		<tbody>${jobs.map(job => {
			const report = job.last_report || {};
			const status = job.last_status === "succeeded" ? '<span class="pill green">正常</span>'
				: job.last_status === "failed" ? '<span class="pill red">失败</span>'
				: job.last_status === "running" ? '<span class="pill blue">运行中</span>' : '<span class="pill">未运行</span>';
			return `<tr><td class="td-title"><div class="title-strong">${esc(job.name)}</div><div class="subline">${esc(job.description)}</div></td><td>${esc(job.class)}</td><td>${status}${job.last_error ? `<div class="subline">${esc(truncate(job.last_error, 120))}</div>` : ""}</td><td>${Number(report.reclaimed || 0)} 条 · ${fmtBytes(report.bytes || 0)}</td><td>${fmtTime(job.next_run_at)}</td></tr>`;
		}).join("")}</tbody></table>` : `<div class="empty">维护任务尚未完成首次注册。</div>`;
	return `<section class="surface section"><div class="section-head"><h2>数据生命周期</h2><span class="count">${jobs.length}</span><span class="spacer"></span>${toolbar}</div>${rows}</section>`;
}

function renderCapabilityRows(query = "") {
  if (!state.capabilities.length) return '<div class="empty">能力目录为空。</div>';
  const terms = query.trim().toLowerCase().split(/\s+/);
  const effects = { read: "只读", write: "写入", execute: "执行" };
  const rows = state.capabilities.map(item => {
    const effect = effects[item.effect] || item.effect;
    const scope = [item.required_action, item.approval_required && "需确认", item.group_allowed === false && "群聊禁用"].filter(Boolean).join(" · ");
    const text = [item.title, item.name, item.description, item.domain_label, item.domain, scope, effect, item.effect].join(" ").toLowerCase();
    if (!terms.every(term => text.includes(term))) return "";
    return `<tr><td class="td-title"><div class="title-strong">${esc(item.title || item.name)}</div>
      ${item.title ? `<div class="subline">${esc(item.name)}</div>` : ""}
      <div class="subline">${esc(truncate(item.description, 100))}</div></td>
      <td>${esc(item.domain_label || item.domain)}</td>
      <td>${item.maturity === "stable" ? '<span class="pill green">稳定</span>' : '<span class="pill amber">实验</span>'}</td>
      <td>${esc(effect)}<div class="subline">${esc(scope)}</div></td>
      <td>${Number(item.usage_30d || 0)}</td><td>${Number(item.failures_30d || 0)}</td><td>${fmtTime(item.last_used_at) || "未使用"}</td></tr>`;
  }).join("");
  if (!rows) return '<div class="empty">没有匹配的能力，请换个关键词。</div>';
  return `<table class="data-table"><thead><tr><th>能力</th><th>领域</th><th>成熟度</th><th>操作与权限</th><th>近30天调用</th><th>失败</th><th>最后使用</th></tr></thead><tbody>${rows}</tbody></table>`;
}

function openAssistantPanel() {
  const owner = state;
  if (owner.assistantPanel || ihtmlWorkspace) return;
  const { signal } = owner.controller;
  const inspector = root.querySelector("#inspector");
  owner.chatScope = assistantScope(owner, navItems(), !!inspector?.getClientRects().length && !!selectedItem()?.item);
  const panel = owner.assistantPanel = document.createElement("dialog");
  panel.className = "assistant-panel";
  panel.setAttribute("aria-label", "问助手");
  panel.innerHTML = renderChatRoute(true);
  const finish = () => {
    signal.removeEventListener("abort", finish);
    if (owner.assistantPanel !== panel) return;
    owner.assistantPanel = null;
    owner.chatScope = null;
    if (owner === state) disposeIHTMLWorkspace();
    panel.close();
    panel.remove();
  };
  const requestClose = event => {
    event.preventDefault();
    if (ihtmlWorkspace?.chat.busy) {
      panel.querySelector("[data-draft-status]").textContent = "助手还在处理。可以先停止本轮，再关闭。";
      return;
    }
    finish();
  };
  panel.querySelector("[data-close]").onclick = requestClose;
  panel.addEventListener("cancel", requestClose);
  panel.addEventListener("close", finish, { once: true });
  signal.addEventListener("abort", finish, { once: true });
  document.body.append(panel);
  panel.showModal();
  void refreshPages(owner, getIHTMLTicket, { esc, icon });
  scheduleIHTMLWorkspaceMount();
}

function renderChatRoute(panel = false) {
  const scope = state.chatScope;
  return `<div class="assistant-tools">
      ${panel ? '<h2>AI 助手</h2>' : ""}
      ${scope ? `<button type="button" data-action="forget-scope" title="取消关联" aria-label="取消关联 ${esc(scope.title)}">${esc(scope.title)} ${icon("x")}</button>` : ""}
      <div data-created-pages aria-live="polite"></div>
      ${panel ? `<button type="button" data-action="capture-page">生成页面</button>
        <button class="icon-btn" type="button" data-close aria-label="关闭助手" title="关闭助手">${icon("x")}</button>` : ""}
      <span role="status" data-draft-status></span>
    </div>
    <div class="ihtml-assistant-host" id="ihtmlAssistant">
    <div class="empty" role="status">正在连接助手…</div></div>`;
}

function renderWorkspaceRoute() {
  return `
    <section class="ihtml-workspace-shell">
      <div class="workspace-strip">
        <button type="button" class="icon-btn" data-action="all-pages" aria-label="搜索我的页面" title="搜索我的页面" hidden>${icon("list")}</button>
        <nav class="ihtml-workspace-menu" id="ihtmlWorkspaceMenu" aria-label="切换页面"></nav>
        <span role="status" data-draft-status></span>
      </div>
      <div class="ihtml-workspace-host" id="ihtmlWorkspace"><div class="empty" role="status">正在打开工作台…</div></div>
    </section>`;
}

function disposeIHTMLWorkspace() {
  ihtmlMountGeneration++;
  if (!ihtmlWorkspace) return;
  if (ihtmlMountOwner.chatOnly && String(state.me?.id || "") === ihtmlMountOwner.userID) {
    // Unsent text stays in the current account's memory. A contextual draft
    // is never sent from the home composer or restored against another task.
    const { host, draftKey } = ihtmlMountOwner;
    const input = host?.querySelector?.(".ihtml-chat-foot textarea");
    if (input && state.assistantDrafts) {
      const drafts = state.assistantDrafts;
      drafts.delete(draftKey);
      if (input.value) drafts.set(draftKey, input.value);
      if (drafts.size > 8) drafts.delete(drafts.keys().next().value);
    }
    // getMessages() returns display text without the original message IDs.
    const messages = ihtmlWorkspace.chat.getMessages().map((m, index) => ({ ...m, id: `snapshot-${index}` }));
    assistantDisplay = { userID: ihtmlMountOwner.userID, messages };
  }
  ihtmlMountOwner.stopTheme?.();
  try { ihtmlWorkspace.destroy(); } catch { /* already detached */ }
  ihtmlWorkspace = null;
  ihtmlMountOwner = { chatOnly: false, userID: "" };
}

function scheduleIHTMLWorkspaceMount(question) {
  const generation = ihtmlMountGeneration;
  const owner = state;
  const panel = owner.assistantPanel;
  const chatOnly = !!panel || owner.route === "chat";
  const current = () => owner === state && generation === ihtmlMountGeneration && panel === owner.assistantPanel;
  let restored = false;
  const restore = async () => {
    if (!chatOnly) return;
    try {
      const page = await api("/api/assistant/history", { quiet: true, timeoutMs: 5000 });
      if (current()) {
        assistantDisplay = { userID: String(owner.me.id), messages: historyMessages(page), operations: page.pending?.operations };
        restored = true;
      }
    } catch {
      if (current()) addLog("chat", "WARN", "历史记录暂未同步，可在对话记录中重新查看。");
    }
  };
  queueMicrotask(async () => {
    if (!current()) return;
    const host = (panel || document).querySelector(chatOnly ? "#ihtmlAssistant" : "#ihtmlWorkspace");
    if (!host) return;
    let views;
    try {
      [views] = await Promise.all([
        chatOnly ? null : import("./data-view.js"),
        loadWorkspaceAssets(chatOnly), restore(),
      ]);
    } catch {
      if (!current()) return;
      host.innerHTML = '<div class="empty" role="alert">资源加载失败，请检查网络连接。<button class="btn" type="button">重新加载</button></div>';
      host.querySelector("button").onclick = () => {
        host.textContent = "正在重新连接…";
        scheduleIHTMLWorkspaceMount();
      };
      return;
    }
    if (!current()) return;
    host.replaceChildren();
    // A direct request exists for this mount only. Retries and restored forms stay drafts.
    mountIHTMLWorkspace(generation, restored ? question : undefined);
    if (views && ihtmlWorkspace) {
      views.bindDataViews(host, ihtmlWorkspace);
      ihtmlMountOwner.stopTheme = bindWorkspaceTheme(host);
    }
  });
}

async function getIHTMLTicket() {
  const userID = String(state.me?.id || "");
  if (!userID) throw new Error("工作台用户身份不可用");
  const now = Date.now();
  if (ihtmlTicket.userID === userID && ihtmlTicket.token && ihtmlTicket.expiresAt > now + 30_000) {
    return ihtmlTicket.token;
  }
  if (ihtmlTicketPromise.userID === userID && ihtmlTicketPromise.value) return ihtmlTicketPromise.value;
  const request = api("/api/ihtml/ticket", { method: "POST" })
    .then(data => {
      const expiresAt = Date.parse(data.expires_at || "");
      if (!data.token || !Number.isFinite(expiresAt)) throw new Error("工作台连接票据无效");
      if (String(state.me?.id || "") !== userID) throw new Error("工作台用户身份已变更");
      ihtmlTicket = { userID, token: data.token, expiresAt };
      return data.token;
    })
    .finally(() => {
      if (ihtmlTicketPromise.value === request) ihtmlTicketPromise = { userID: "", value: null };
    });
  ihtmlTicketPromise = { userID, value: request };
  return request;
}

function resetIHTMLAuth() {
  ihtmlTicket = { userID: "", token: "", expiresAt: 0 };
  ihtmlTicketPromise = { userID: "", value: null };
  assistantDisplay = { userID: "", messages: [] };
}

function mountIHTMLWorkspace(generation, question) {
  const panel = state.assistantPanel;
  const chatOnly = !!panel || state.route === "chat";
  if (generation !== ihtmlMountGeneration || (!chatOnly && state.route !== "workspace")) return;
  const host = (panel || document).querySelector(chatOnly ? "#ihtmlAssistant" : "#ihtmlWorkspace");
  const menu = chatOnly ? null : document.querySelector("#ihtmlWorkspaceMenu");
  const mount = chatOnly ? window.ihtml?.mountChat : window.ihtml?.mount;
  if (!host || (!chatOnly && !menu) || typeof mount !== "function") {
    if (host) host.textContent = "ihtml 内核未加载。";
    return;
  }
  try {
    if (generation !== ihtmlMountGeneration) return;
    if (chatOnly) host.textContent = "";
    const snapshot = chatOnly && assistantDisplay.userID === String(state.me.id) ? assistantDisplay : null;
    const account = state.me.id;
    const draftKey = panel ? state.route + ":" + (state.chatScope?.title || "") : "chat";
    const direct = !panel && state.chatDraft;
    const draft = direct || state.assistantDrafts?.get(draftKey);
    let opening = true;
    let beforeTurn, savedPages;
    const assertCurrent = signal => {
      if (generation !== ihtmlMountGeneration || account !== state.me?.id || !chatOnly || panel !== state.assistantPanel || signal?.aborted) {
        throw new Error("当前会话已切换。");
      }
    };
    ihtmlWorkspace = mount.call(window.ihtml, host, {
      base: new URL("/ui/", window.location.origin).toString(),
      auth: getIHTMLTicket,
      connectionAuth: getIHTMLTicket,
      tasks: chatOnly ? {
        title: "任务进度",
        list({ cursor, signal }) {
          assertCurrent(signal);
          return api(`/api/task-board?view=jobs&limit=10&offset=${encodeURIComponent(cursor || "0")}`, { quiet: true, signal });
        },
        control(request) {
          assertCurrent(request.signal);
          return sendDispatch(api, request);
        },
        open({ id, signal }) {
          assertCurrent(signal);
          // Navigating away destroys the chat connection. Keep a live turn
          // intact and never interpret a review link as an approval.
          if (ihtmlWorkspace?.chat?.busy || !Number.isSafeInteger(Number(id)) || Number(id) <= 0) throw new Error("暂时无法打开任务。");
          return loadRoute("tasks", { taskID: Number(id) });
        },
      } : undefined,
      // The SDK's automatic probe sees the wallpaper behind our light glass.
      // Bind it to the surface palette so forms and generated views match.
      theme: {
        mode: "light", primary: "var(--blue)", bg: "var(--bg)",
        text: "var(--text)", muted: "var(--muted)",
      },
      locale: "zh",
      strings: {
        new_session: "清屏",
        review_confirmation_request: "请核对选中的待确认操作。暂不执行。",
        restore_confirmation: "核对并恢复确认",
        restore_confirmation_hint: "重新检查待确认记录。确认或拒绝前不会执行。",
        agent_deep_hint: "根据目标查阅资料，按你的权限调用工具。",
        session_reset: "已清空本页显示。对话上下文仍保留，可在网页助手里开启新话题。",
        ...(chatOnly ? {
          jobs_pause: "暂停派发",
          jobs_resume: "恢复派发",
          jobs_open_failed: "暂时无法打开任务，请在本轮对话结束后重试。",
          welcome: draft || snapshot?.messages?.length
            ? "需要确认时，请先核对操作对象和影响。"
            : "<strong>今天想做什么？</strong>可以查进度、整理材料，或把常看的结果做成页面。",
          composer_placeholder: "输入问题或描述工作目标…",
        } : {
          empty_title: "想把哪些信息放在一起？",
          empty_chat_hint: "告诉助手你想看什么，例如按成员整理本周交付。生成的页面会保存在这里。",
          empty_start: "描述你的页面",
          chat_entry: "页面助手",
          composer_placeholder: "描述要新建的页面，或告诉我哪里需要调整…",
          welcome: "你可以提问，或说明要如何调整当前页面。",
        }),
      },
      starters: chatOnly && !draft && !state.chatScope ? ["帮我排一下今天的优先级", "整理本周进展和阻塞", "哪些材料还需要处理？"] : undefined,
      onChatEvent: async event => {
        if (generation !== ihtmlMountGeneration || account !== state.me?.id || event.background_replay) return;
        if (chatOnly && event.type === "tool_result" && ["ui_publish_page", "ui_apply_items"].includes(event.tool_name)) {
          savedPages ??= new Set();
          if (event.tool_status === "success" && Array.isArray(event.tool_result?.workspace_pages)) {
            for (const name of event.tool_result.workspace_pages) savedPages.add(name);
          }
          return;
        }
        if (!["assistant_done", "turn_error", "turn_paused"].includes(event.type) || event.continuation_pending) return;
        const note = (panel || root).querySelector?.("[data-draft-status]");
        if (note) note.textContent = "";
        if (chatOnly && event.type === "assistant_done") {
          void refreshPages(state, getIHTMLTicket, { esc, icon }, beforeTurn ?? state.workspacePages, savedPages);
        }
        if (event.type !== "turn_paused") beforeTurn = savedPages = undefined;
        if (!state.me.is_superadmin) return;
        const me = await api("/api/me", { quiet: true });
        if (generation !== ihtmlMountGeneration || me.id !== state.me?.id) return;
        state.currentModel = me.current_model || "";
        state.modelObservation = me.model_observation;
        updateModelDisplay();
      },
      routing: "memory",
      page: state.workspacePage,
      menu,
      chatEntry: true,
      chatHeader: chatOnly ? "none" : undefined,
      storageKey: `nbco-${chatOnly ? "assistant" : "dynamic-workspace"}:${state.me.id}`,
      scriptNonce: root.dataset.cspNonce || "",
      onAuthError: resetIHTMLAuth,
      contextProvider: chatOnly ? () => {
        // Capture before sending. A concurrent directory read can resolve
        // with the just-published page before assistant_done is delivered.
        beforeTurn = state.workspacePages;
        return { page: { path: "/chat", title: "AI 助手", visible_text: "", ...state.chatScope } };
      } : undefined,
      initialMessages: snapshot?.messages,
      initialOperations: snapshot?.operations,
      params: snapshot?.operations?.length ? { nbco_preview: "1" } : undefined,
      onChange: navState => {
        if (chatOnly || generation !== ihtmlMountGeneration || account !== state.me?.id) return;
        const page = normalizeWorkspacePage(navState?.page);
        state.workspacePages = pageList(navState.pages || []);
        // ihtml renders the host menu in registry order before onChange.
        menu.querySelectorAll(".mi").forEach((button, i) => {
          const entry = state.workspacePages[i];
          if (!entry || !button.lastElementChild) return;
          button.lastElementChild.textContent = entry.title;
          button.title = entry.title + " · " + entry.name;
        });
        const active = state.workspacePages.find(entry => entry.name === page);
        document.title = `${active?.title || "我的页面"} · ${brandName}`;
        rememberPage(account, page);
        const all = root.querySelector(".workspace-strip [data-action=all-pages]");
        if (all) all.hidden = !state.workspacePages.length;
        const note = root.querySelector("[data-draft-status]");
        if (note) note.textContent = opening && state.workspacePage && state.workspacePage !== page
          ? "原页面已不可用，当前只显示你能访问的页面。" : "";
        opening = false;
        menu.querySelector('[aria-current="page"]')?.scrollIntoView({ block: "nearest", inline: "nearest" });
        if (page === state.workspacePage) return;
        state.workspacePage = page;
        syncBrowserLocation();
      },
    });
    ihtmlMountOwner = { chatOnly, userID: String(state.me.id), host, draftKey };
    if (chatOnly && draft) {
      const instance = ihtmlWorkspace;
      instance.ready().then(async () => {
        if (generation !== ihtmlMountGeneration || instance !== ihtmlWorkspace || (direct && state.chatDraft !== direct)) return;
        if (host.querySelector?.("textarea")?.value) return;
        if (!instance.chat.draft(draft)) return;
        if (direct) state.chatDraft = "";
        if (direct && question === direct && !snapshot?.operations?.length) await instance.chat.send();
      }).catch(() => {
        if (generation === ihtmlMountGeneration) addLog("chat", "WARN", "对话未就绪，请核对发送状态。");
      });
    }
  } catch (err) {
    host.textContent = `ihtml 启动失败：${err.message}`;
    addLog("ihtml", "ERROR", err.message);
  }
}

function renderInspector() {
  const el = document.querySelector("#inspector");
  if (!el) return;
  if (state.loading) { el.replaceChildren(); return; }
  if (state.search?.query || ["chat", "workspace", "people", "expenses"].includes(state.route)) {
    el.replaceChildren();
    return;
  }
  if (state.route === "learning") {
    const usage = state.learning?.asset_usage_30d || {};
    const stats = state.evals?.stats || {};
    if (state.learningTab === "practices") {
      el.innerHTML = inspectorFrame("经验如何复用", "school", `<div class="practice-guide">
        <strong>审核后生效</strong><p>人工验收通过后，工作机总结和正式退回意见可以生成草稿。请先核对步骤，再发布到当前项目。</p>
        <strong>同项目、同主题、同类任务</strong><p>优先匹配更长的短语。长度相同时，参考当前版本被采纳后的首次验收结果。</p>
        <strong>跟踪首次验收</strong><p>通过率按首次通过数除以首次人工验收数计算。重试、自动完成和返工后的验收不重复计数。</p>
        <p>请使用支持项目经验的新版工作机。可在「AI 员工」查看客户端版本和更新提示。</p>
      </div>`);
    } else {
      el.innerHTML = inspectorFrame("学习与评测", "school", `<dl class="kv">
        <dt>待审核候选</dt><dd>${state.learning?.candidates?.length || 0}</dd>
        <dt>实际加载技能</dt><dd>${Number(usage.loaded || 0)}</dd>
        <dt>部分完成 / 失败</dt><dd>${Number(usage.partial || 0)} / ${Number(usage.failed || 0)}</dd>
        <dt>评测通过</dt><dd>${Number(stats.passing_cases || 0)} / ${Number(stats.enabled_cases || 0)}</dd></dl>`);
    }
    return;
  }
  if (state.route === "model") {
    el.innerHTML = state.me?.is_superadmin ? inspectorFrame("工具权限", "tools", capabilitySummary()) : "";
    return;
  }
	if (state.route === "ops") {
		const health = state.ops?.product_health || {};
		el.innerHTML = inspectorFrame("运行概况", "activity", `<p class="form-hint">失败按近 24 小时统计，积压和待处理为当前值。</p><dl class="kv"><dt>对话失败</dt><dd>${Number(health.conversation_failures_24h || 0)}</dd><dt>Agent 动作失败</dt><dd>${Number(health.action_failures_24h || 0)}</dd><dt>定时投递失败</dt><dd>${Number(health.delivery_failures_24h || 0)}</dd><dt>外部通知失败 / 不确定</dt><dd>${Number(health.notification_failures_24h || 0)} / ${Number(health.notification_uncertain || 0)}</dd><dt>渠道动作失败 / 中断</dt><dd>${Number(health.external_action_failures_24h || 0)} / ${Number(health.external_action_uncertain || 0)}</dd><dt>领域事件失败 / 积压</dt><dd>${Number(health.domain_outbox_failures_24h || 0)} / ${Number(health.domain_outbox_backlog || 0)}</dd><dt>Telegram 入站失败 / 积压</dt><dd>${Number(health.telegram_inbound_failures_24h || 0)} / ${Number(health.telegram_inbound_backlog || 0)}</dd><dt>Telegram 分片失败 / 不确定</dt><dd>${Number(health.telegram_delivery_failures_24h || 0)} / ${Number(health.telegram_delivery_uncertain || 0)}</dd><dt>Worker 模型失败 / 不确定</dt><dd>${Number(health.worker_llm_failures_24h || 0)} / ${Number(health.worker_llm_uncertain || 0)}</dd><dt>Worker 待输入</dt><dd>${Number(health.worker_needs_input || 0)}</dd></dl>`);
		return;
	}
  const selected = selectedItem();
  if (!selected?.item) {
    // A live refresh can remove the item while its details are still open.
    el.closest(".inspector-dialog[open]")?.close();
    if (["command", "workers", "files"].includes(state.route)) {
      el.replaceChildren();
      return;
    }
    if (state.route === "schedules") {
      el.innerHTML = inspectorFrame("接收提醒", "calendar-time", `<p class="form-hint">单次和固定间隔提醒按本地时间设置。每周重复的提醒使用公司时区 ${esc(state.scheduleZone)}。</p>
        <button class="btn" data-action="open-inbox">${icon("bell")}查看站内通知</button>`);
      return;
    }
    if (state.route === "tasks") {
      el.innerHTML = inspectorFrame("常用操作", "clipboard-list", `<div class="quick-links">
        <button data-action="open-inbox">${icon("bell")}<span><strong>站内通知</strong><small>查看派单、返工和提醒</small></span></button>
        <button data-route="files">${icon("file-upload")}<span><strong>上传资料</strong><small>先保存文件，需要时再发起分析</small></span></button>
        ${canUseTool("create_worker") ? `<button data-route="workers">${icon("robot")}<span><strong>接入 AI 员工</strong><small>创建账号，连接执行任务的工作机</small></span></button>` : ""}
        ${state.me.is_superadmin ? `<button data-route="model">${icon("brain")}<span><strong>管理模型</strong><small>查看当前模型和可用的服务</small></span></button>` : ""}
      </div>`);
    } else {
      el.replaceChildren();
    }
    return;
  }
  if (selected.kind === "file") {
    el.innerHTML = inspectorFrame("文件详情", "file-description", fileInspector(selected.item));
    return;
  }
  if (selected.kind === "task") {
    el.innerHTML = inspectorFrame("任务详情", "checkbox", taskInspector(selected.item));
    return;
  }
  if (selected.kind === "workerRun") {
    el.innerHTML = inspectorFrame("Worker 执行详情", "player-play", workerRunInspector(selected.item));
    return;
  }
  if (selected.kind === "schedule") {
    el.innerHTML = inspectorFrame("定时自动化", "calendar-time", scheduleInspector(selected.item));
    return;
  }
  if (selected.kind === "worker") {
    el.innerHTML = inspectorFrame("工作机详情", "robot", workerInspector(selected.item));
    return;
  }
  el.innerHTML = inspectorFrame("上下文检查器", "clipboard-list", `<div class="empty">暂无详情。</div>`);
}

function inspectorFrame(title, ico, body) {
  return `
    <div class="inspector-head">${icon(ico)}<h2>${esc(title)}</h2>
      <button class="btn inspector-ask" type="button" data-action="focus-chat">${icon("sparkles")}问助手</button>
      <button class="btn subtle inspector-close" data-action="close-inspector" aria-label="关闭详情">${icon("x")}关闭</button></div>
    <div class="inspector-body">${body}</div>`;
}

function fileInspector(file) {
  const details = `<dl class="kv">
    <dt>文件</dt><dd>${esc(file.original_name)}</dd>
    <dt>类型</dt><dd>${esc(file.mime_type || typeLabel(file))}</dd>
    <dt>大小</dt><dd>${fmtBytes(file.size_bytes)}</dd>
    ${file.created_at ? `<dt>上传时间</dt><dd>${fmtTime(file.created_at)}</dd>` : ""}
    <dt>文件 ID</dt><dd>#${file.id}</dd>
  </dl>
  <button class="btn" data-action="download-file" data-id="${file.id}" data-filename="${esc(file.original_name)}">${icon("download")}下载原文件</button>
  ${file.purpose === "task_delivery" ? '<p class="form-hint">任务交付附件，不会自动加入待处理材料。</p>' : ""}`;
  if (!canStartWorkflow()) return details;
  const workers = state.workers.filter(w => w.status === "active");
  if (!workers.length) {
    return `${details}<div class="form">
      <p class="form-hint">${state.workersLoaded ? "资料分析需要可用的 AI 员工。接入后即可选择文件派发任务。" : "无法加载 AI 员工，请刷新后重试。"}</p>
      <button class="btn" data-route="workers">${icon("robot")}查看 AI 员工</button>
    </div>`;
  }
  const draft = state.materialDraft;
  const automatic = workers.some(w => w.owner_id === state.me.id);
  const selected = state.selectedFiles.has(file.id);
  const workerChoices = workers.map(w => `<option value="${w.id}" ${String(w.id) === draft.worker ? "selected" : ""}>${esc(w.name)} · #${w.id} · ${workerConnection(w)}${w.requires_upgrade ? " · 需更新" : ""}</option>`).join("");
  return `${details}
    <fieldset class="form material-form" ${state.workflowPending ? "disabled" : ""}>
      <legend>资料分析 · 已选 ${state.selectedFiles.size} 个文件</legend>
      ${!selected ? `<button class="btn" data-action="add-analysis-file" data-id="${file.id}">${icon("plus")}加入当前文件</button>` : ""}
      ${state.selectedFiles.size ? `<ul class="analysis-files">${selectionList(state.selectedFiles, esc)}</ul>` : '<p class="form-hint">请先勾选需要分析的文件。</p>'}
      <label class="field">整理目标<textarea class="textarea" id="materialInstruction" data-material="instruction" placeholder="例如提取各方的交付日期、联系人和待确认问题">${esc(draft.instruction)}</textarea></label>
      <label class="field">AI 员工<select class="select" id="materialWorker" data-material="worker">
        <option value="">${automatic ? "自动选择我名下的员工" : "请选择 AI 员工"}</option>${workerChoices}</select></label>
      ${workers.some(w => w.requires_upgrade || !workerSummary(w).active) ? '<span class="form-hint">自动选择优先派给活跃且兼容的工作机。离线或需更新时，任务会留在队列。</span>' : ""}
      <label class="field">任务标题<input class="input" id="materialTitle" data-material="title" value="${esc(draft.title)}"></label>
      <button class="btn primary" data-action="start-material" ${state.selectedFiles.size ? "" : "disabled"}>${icon("send")}派发分析任务</button>
      ${actionResult("只发送上方已选的文件。")}
    </fieldset>`;
}

function changeSelection(files, checked) {
  if (!canStartWorkflow() || state.workflowPending) return;
  setFileSelection(state.selectedFiles, files, checked);
  for (const button of document.querySelectorAll("[data-action=toggle-file]")) {
    button.checked = state.selectedFiles.has(Number(button.dataset.id));
  }
  for (const button of document.querySelectorAll("[data-action=toggle-material]")) {
    const item = visibleMaterials(state).find(row => row.id === Number(button.dataset.id));
    const count = item?.files.filter(f => state.selectedFiles.has(f.id)).length || 0;
    button.checked = count > 0 && count === item.files.length;
    button.indeterminate = count > 0 && count < item.files.length;
  }
  const count = state.selectedFiles.size;
  for (const el of document.querySelectorAll("[data-selection-count]")) {
    el.textContent = count;
    el.closest("button").disabled = !count;
  }
  for (const el of document.querySelectorAll("[data-action=clear-analysis]")) el.hidden = !count;
  if (state.selected?.kind === "file") renderInspector();
}

function executionLabel(run) {
  return `RUN-${esc(run.id)} · ${statusPill(run.dispatch_paused ? "dispatch_paused" : run.status)} · ${esc(run.attempts || 0)} 次尝试`;
}

function taskInspector(task) {
  const participants = taskParticipantText(task);
  const revision = esc(task.revision);
  const draft = taskDraft(state, task.id, invokeTool);
  const actions = taskActionsHTML(task, state.me, draft, { esc, icon, fmtBytes });
  const waiting = Number(task.remaining_dependencies || 0);
  const priority = { high: "高", normal: "普通", low: "低" }[task.priority] || task.priority || "普通";
  return `
    <h3 class="task-detail-title"><span>#${task.id}</span> ${esc(task.title)}</h3>
    <dl class="kv task-info">
      <dt>状态</dt><dd>${statusPill(task.status)} · v${revision}</dd>
      <dt>责任人</dt><dd>${esc(task.assignee_name || "未指定")}</dd>
      <dt>截止</dt><dd>${fmtTime(task.deadline) || "未设定"}</dd>
      ${task.dependency_count ? `<dt>前置任务</dt><dd>${waiting ? `还有 ${waiting} 项未通过验收` : "已全部验收"}</dd>` : ""}
      ${task.submitted_by ? `<dt>最近提交</dt><dd>${esc(task.submitted_by_name || `用户 #${task.submitted_by}`)} ${fmtTime(task.submitted_at)}</dd>` : ""}
      ${task.cancel_reason ? `<dt>取消原因</dt><dd>${esc(task.cancel_reason)}</dd>` : ""}
      ${task.superseded_by ? `<dt>替代任务</dt><dd>${taskAnchor(task.superseded_by)}</dd>` : ""}
      ${task.execution ? `<dt>最近执行</dt><dd data-run-state>${executionLabel(task.execution)}</dd>` : ""}
    </dl>
    <div class="toolbar" data-dispatch-zone>${dispatchHTML(task, esc)}</div>
    <div data-dispatch-feedback role="status"></div>
    ${taskUpdatesHTML(task, { esc, fmtTime })}
    ${task.execution?.last_error ? `<div class="result bad">${esc(task.execution.last_error)}</div>` : ""}
    ${task.goal ? `<div class="task-note"><strong>目标</strong>${esc(task.goal)}</div>` : ""}
    ${task.description && task.execution?.result_handler === "material_learning.v1" ?
      `<details class="task-meta"><summary>查看给 AI 员工的完整指令</summary><div class="task-note">${esc(task.description)}</div></details>` :
      task.description ? `<div class="task-note"><strong>任务说明</strong>${esc(task.description)}</div>` : ""}
    ${task.acceptance ? `<div class="task-note"><strong>验收标准</strong>${esc(task.acceptance)}</div>` : ""}
    <details class="task-activity" data-task="${task.id}" data-revision="${revision}">
      <summary>查看交付文件、清单和进度</summary>
      <div class="activity-feed"></div><div class="form-error" role="alert"></div>
    </details>
    <details class="task-meta">
      <summary>参与者与时间记录</summary>
      <dl class="kv task-info">
        <dt>发起人</dt><dd>${esc(task.assigner_name || "未指定")}</dd>
        <dt>参与者</dt><dd>${esc(participants || "无额外参与者")}</dd>
        <dt>优先级</dt><dd>${esc(priority)}</dd>
        <dt>创建</dt><dd>${fmtTime(task.created_at)}</dd>
        <dt>更新</dt><dd>${fmtTime(task.updated_at)}（${fmtAge(task.updated_at)}）</dd>
        <dt>催办次数</dt><dd>${esc(task.nudge_count || 0)}</dd>
      </dl>
      <div class="inline-actions">${taskAnchor(task.id, `打开任务链接 #${task.id}`)}
        <a class="task-link" data-action="open-scope" href="?view=tasks&amp;project_id=${task.project_id}">项目 #${task.project_id} 的任务</a>
      </div>
    </details>
    ${actions}`;
}

function workerRunInspector(run) {
  if (!run) return `<div class="empty">执行记录不存在或已刷新。</div>`;
  return `<dl class="kv">
    <dt>执行</dt><dd>RUN-${esc(run.id)} ${esc(run.title)}</dd>
    <dt>状态</dt><dd>${statusPill(run.dispatch_paused ? "dispatch_paused" : run.status)}</dd>
    <dt>业务任务</dt><dd>${run.task_id ? `${taskAnchor(run.task_id)} · v${esc(run.task_revision || 1)}` : "独立执行"}</dd>
    <dt>Worker</dt><dd>${esc(run.worker_name || `#${run.worker_id}`)}</dd>
    <dt>发起人</dt><dd>${esc(run.requested_by_name || `#${run.requested_by}`)}</dd>
    <dt>执行器</dt><dd>${esc(run.executor || "agent")}</dd>
    <dt>证据层级</dt><dd>${esc(workerEvidenceScopeText(run.evidence_scope))}</dd>
    <dt>执行层结果</dt><dd>${esc(run.outcome || "尚未结束")}${run.exit_code !== null && run.exit_code !== undefined ? ` · exit ${esc(run.exit_code)}` : ""}</dd>
    <dt>上下文</dt><dd>${esc(run.scope_title || run.scope_key || "默认")}</dd>
    <dt>尝试 / 失败</dt><dd>${esc(run.attempts || 0)} / ${esc(run.failures || 0)}</dd>
    <dt>创建</dt><dd>${fmtTime(run.created_at)}</dd>
    <dt>更新</dt><dd>${fmtTime(run.updated_at)}</dd>
  </dl>
  ${run.last_error ? `<div class="result bad">${esc(run.last_error)}</div>` : ""}
  ${run.summary ? `<div class="result"><strong>执行摘要</strong><br>${esc(run.summary)}</div>` : ""}`;
}

function workerEvidenceScopeText(scope) {
  if (scope === "process_execution") return "进程执行证据，不等于业务验收";
  if (scope === "agent_submission") return "Agent 提交证据，不等于独立验收";
  return "执行记录";
}

function scheduleInspector(s) {
  return `
    <dl class="kv">
      <dt>规则</dt><dd>#${s.id} ${esc(scheduleTitle(s))}</dd>
      <dt>状态</dt><dd>${scheduleStatus(s)}</dd>
      <dt>目标</dt><dd>${esc(scheduleTarget(s))}</dd>
      <dt>创建人</dt><dd>${esc(s.creator_name || "")}</dd>
      <dt>类型</dt><dd>${esc(({ daily: "每日", once: "单次", repeat: "重复" })[s.kind] || s.kind)}</dd>
      <dt>模式</dt><dd>${s.mode === "ai" ? "AI 处理" : "原文提醒"}</dd>
      <dt>接收策略</dt><dd>${s.recipient_policy === "mandatory" ? "强制接收" : "可退订"}</dd>
      ${s.status === "active" ? `<dt>下次（本地）</dt><dd>${fmtTime(s.fire_at) || ""}</dd>` : ""}
      <dt>上次触发</dt><dd>${fmtTime(s.last_fired) || "未触发"}</dd>
      <dt>创建时间</dt><dd>${fmtTime(s.created_at) || ""}</dd>
    </dl>
    <p class="form-hint">${esc(frequency(s, state.scheduleZone))}</p>
    ${s.source_kind || !s.message ? "" : `<div class="result">${esc(s.message)}</div>`}
    ${scheduleActions(s, state.me, esc)}`;
}

function workerInspector(worker) {
  const c = worker.capability || {};
  return `
    <dl class="kv">
      <dt>AI 员工</dt><dd>#${worker.id} ${esc(worker.name)}</dd>
      <dt>状态</dt><dd>${workerStatus(worker)}</dd>
      <dt>最后联系</dt><dd>${fmtTime(worker.last_seen) || "尚未收到心跳"}</dd>
      <dt>权限</dt><dd>${worker.admin ? "管理员" : "普通员工"}</dd>
    </dl>
    ${workerDiagnostics(worker, state.workerRoutes, { esc, fmtTime })}
    ${worker.capability ? `<details class="worker-capabilities"><summary>工作目录与能力</summary><dl class="kv">
      <dt>工作目录</dt><dd>${esc(c.Workdir || c.workdir || "未上报")}</dd>
      <dt>能力</dt><dd>${esc((c.Capabilities || c.capabilities || []).join(" / "))}</dd>
    </dl></details>` : ""}
    ${worker.status !== "disabled" && worker.binding_expires_at ? `<div class="result">绑定码有效期至 ${fmtTime(worker.binding_expires_at)}</div>
      <button class="btn primary" data-action="view-worker-binding" data-id="${worker.id}">查看绑定码</button>` : ""}
    ${worker.status !== "disabled" && canUseTool("issue_worker_bind_code") ? `<button class="btn" data-action="draft-worker" data-id="${worker.id}">去对话补发绑定码</button>` : ""}`;
}

function upgradeForm() {
  return `
    <div class="form upgrade-form">
      <div class="form-row">
        <div class="field"><label for="upgradeRef">Git 版本</label><input class="input" id="upgradeRef" value="origin/main"></div>
        <div class="field"><label for="upgradeWorker">管理工作机</label><select class="select" id="upgradeWorker">${workerOptions(true)}</select></div>
      </div>
      <div class="field"><label for="upgradeRepo">源码目录</label><input class="input" id="upgradeRepo" placeholder="默认使用 NBCO_REPO_DIR 或 $HOME/src/nbco"></div>
      <div class="field"><label for="upgradeTitle">任务标题</label><input class="input" id="upgradeTitle" placeholder="升级系统到 origin/main"></div>
      <label class="checkline"><input type="checkbox" id="upgradeConfirm">确认执行生产升级工作流</label>
      <button class="btn danger" data-action="start-upgrade">${icon("rocket")}创建升级任务</button>
      <div class="result">管理工作机会依次测试、构建并重启服务。健康检查失败时会尝试回滚。</div>
    </div>`;
}

function modelForm() {
  const ai = state.ai;
  const options = modelOptions(ai, ai.runtime_model || "");
  const catalog = ai.model_list_source === "catalog";
  const source = ai.loaded_models_error ? "目录暂不可用" : (catalog ? "供应商目录" : "网关已加载");
  return `<div class="form">
    <div class="field">
      <label for="modelFilter">${source} <span class="count" id="modelCount" aria-live="polite">${options.count}</span></label>
      <input class="input" id="modelFilter" type="search" placeholder="搜索模型名称" aria-controls="modelSelect">
    </div>
    <div class="field">
      <label for="modelSelect">选择模型</label>
      <select class="select" id="modelSelect" size="${Math.min(7, Math.max(2, (ai.available_models || ai.loaded_models || []).length + 1))}">${options.html}</select>
    </div>
    ${ai.loaded_models_error ? `<div class="result bad" role="alert">${esc(ai.loaded_models_error)} <button class="btn" data-action="refresh">重试</button></div>` : ""}
    <div class="model-controls">
      <label class="checkline"><input type="checkbox" id="streamReasoning" ${ai.stream_reasoning ? "checked" : ""}>展示模型推理过程</label>
      <button class="btn primary" data-action="apply-model" ${state.testingModel || state.savingModel ? "disabled" : ""}>${icon("device-floppy")}保存设置</button>
    </div>
    <div id="model-feedback" role="status">${actionResult(catalog ? "供应商目录可能包含非对话模型。请确认目标模型支持对话和工具调用，保存后对新轮次生效。" : "保存后对新轮次生效。")}</div>
  </div>`;
}

function actionResult(fallback = "等待操作。") {
  if (!state.actionResult) return `<div class="result">${esc(fallback)}</div>`;
  return `<div class="result ${state.actionOK ? "ok" : "bad"}">${esc(state.actionResult)}</div>`;
}

function workerOptions(onlyAdmin) {
  const workers = state.workers.filter(w => w.status === "active" && (!onlyAdmin || w.admin));
  return `<option value="">自动选择</option>` + workers.map(w => `<option value="${w.id}">#${w.id} ${esc(w.name)} · ${workerConnection(w)}${w.admin ? " · 管理员" : ""}</option>`).join("");
}

function opsTable() {
  const ops = state.ops || {};
  const engine = ops.engine || {};
  const eino = ops.eino_runtime || {};
  const semantic = ops.semantic_index || {};
  const files = ops.file_index || {};
  const messages = ops.message_index || {};
  const engineFails = Number(engine.consecutive_fails || 0);
  return `
    <table class="data-table">
      <tbody>
        <tr><th>版本</th><td>${esc(ops.version || "")}</td></tr>
        <tr><th>Go</th><td>${esc(ops.go || "")}</td></tr>
        <tr><th>当前模型</th><td><button class="btn" data-route="model">${esc(state.currentModel || "模型管理")} · ${modelIndicator(state).label}</button></td></tr>
        <tr><th>对话引擎</th><td>${engine.configured ? (engineFails ? `<span class="pill red">连续失败 ${engineFails} 次</span>` : "无连续失败") : `<span class="pill amber">未配置</span>`}</td></tr>
        <tr><th>最近对话错误</th><td>${esc(engine.last_error || "无")}</td></tr>
        <tr><th>Eino 会话</th><td>${Number(eino.sessions || 0)} 个 · ${Number(eino.events || 0)} 条事件 · ${fmtBytes(eino.storage_bytes)}</td></tr>
        <tr><th>待恢复检查点</th><td>${Number(eino.checkpoints || 0)}${eino.last_event_at ? ` · 最近事件 ${fmtTime(eino.last_event_at)}` : ""}</td></tr>
        <tr><th>语义索引</th><td>${semantic.configured ? (semantic.available ? `<span class="pill green">正常</span>` : `<span class="pill red">不可用</span>`) : `<span class="pill amber">未配置</span>`}${semantic.last_sync_at ? ` · 对账 ${fmtTime(semantic.last_sync_at)} · ${Number(semantic.last_sync_docs || 0)} 条` : ""}</td></tr>
        <tr><th>聊天索引</th><td>${messages.configured ? `${Number(messages.indexed || 0)}/${Number(messages.total || 0)} 已索引 · ${Number(messages.pending || 0)} 待补齐` : `<span class="pill amber">未配置向量索引</span>`}</td></tr>
        <tr><th>文件正文索引</th><td>${Number(files.indexed || 0)}/${Number(files.total || 0)} 已索引 · ${Number(files.chunks || 0)} 分块 · ${Number(files.pending || 0)} 待处理 · ${Number(files.processing || 0)} 处理中</td></tr>
        <tr><th>文件向量索引</th><td>${files.vector_configured ? `${Number(files.vector_indexed || 0)} 已索引 · ${Number(files.vector_pending || 0)} 待处理 · ${Number(files.vector_processing || 0)} 处理中 · ${Number(files.vector_failed || 0)} 失败` : `<span class="pill amber">未配置向量索引</span>`}</td></tr>
        <tr><th>文件索引异常</th><td>${Number(files.failed || 0)} 失败 · ${Number(files.unsupported || 0)} 无提取器 · ${Number(files.empty || 0)} 无文本 · ${Number(files.truncated || 0)} 截断</td></tr>
        <tr><th>迁移</th><td><details><summary>查看迁移记录（${ops.migrations?.length || 0}）</summary>${esc((ops.migrations || []).join(", "))}</details></td></tr>
      </tbody>
    </table>`;
}

function capabilitySummary() {
  const total = state.capabilities.length;
  if (!total) return '<p class="form-hint">能力目录为空。</p>';
  const domains = new Map();
  let available = 0;
  for (const c of state.capabilities) {
    const domain = c.domain_label || c.domain || "其他";
    const row = domains.get(domain) || { total: 0, available: 0 };
    row.total++;
    if (c.available) { row.available++; available++; }
    domains.set(domain, row);
  }
  return `<div class="tool-availability">
    <div><strong>${available}</strong> / ${total} 个工具可用</div>
    <meter aria-label="可用工具" max="${total}" value="${available}"></meter>
  </div>
  <table class="data-table tool-domains">
    <thead><tr><th>领域</th><th>可用</th><th>总数</th></tr></thead>
    <tbody>${[...domains.entries()].sort().map(([domain, row]) =>
      `<tr><td>${esc(domain)}</td><td>${row.available}</td><td>${row.total}</td></tr>`).join("")}</tbody>
  </table>`;
}

function renderLogsOnly() {
  const el = document.querySelector("#logs");
  if (!el || !state.logsOpen) return;
  const actionRows = state.actionTurns.map(t => ({
    time: fmtTime(t.created_at),
    source: "action",
    level: actionLogLevel(t),
    message: actionLogMessage(t),
    status: actionOutcomeLabel(t),
    duration: `${Number(t.success_tool_count || 0)}/${Number(t.tool_count || 0)} returned`,
  }));
  const rows = [...actionRows, ...state.logs];
  if (!rows.length) {
    el.innerHTML = `<div class="empty">暂无日志。</div>`;
    return;
  }
  el.innerHTML = `
    ${state.moreActionTurns ? `<p class="task-caption">仅展示最近 ${actionRows.length} 条动作记录</p>` : ""}
    <table class="log-table">
      <thead><tr><th>时间</th><th>来源</th><th>级别</th><th>消息</th><th>状态</th><th>工具/耗时</th></tr></thead>
      <tbody>${rows.map(l => `<tr><td>${l.time}</td><td>${esc(l.source)}</td><td>${logPill(l.level)}</td><td>${esc(l.message)}</td><td>${esc(l.status)}</td><td>${esc(l.duration)}</td></tr>`).join("")}</tbody>
    </table>`;
}

function actionLogLevel(t) {
  const outcome = String(t.outcome || "");
  if (outcome === "action_tool_returned" || outcome === "read_tool_returned" || outcome === "evidence_ok") return "INFO";
  if (outcome === "tool_handler_error") return "ERROR";
  if (outcome.includes("blocked") || outcome.includes("without_success")) return "WARN";
  return "DEBUG";
}

function actionOutcomeLabel(t) {
  const labels = {
    action_tool_returned: "动作工具已返回",
    read_tool_returned: "只读工具已返回",
    answered_without_tool: "未调用工具",
    tool_handler_error: "工具错误",
    pending_approval: "待确认",
    evidence_ok: "历史：曾判定已执行",
    planned_without_tool: "未执行",
    tool_attempted_without_success_evidence: "工具失败",
    blocked_action_evidence: "历史版本拦截",
    blocked_no_tool_completion: "历史版本拦截",
    no_result: "无结果",
  };
  return labels[t.outcome] || t.outcome || "";
}

function actionLogMessage(t) {
  const intent = t.intent ? `「${t.intent}」` : "动作";
  const input = truncate(t.user_text_excerpt || "", 70);
  const reply = truncate(t.reply_excerpt || "", 90);
  const tools = (t.expected_tools || []).join(", ");
  const actualTools = actionToolEvidenceLabel(t);
  const toolHint = actualTools ? `｜工具：${actualTools}` : (tools ? `｜计划工具：${tools}` : "");
  const diag = t.evidence?.turn_context;
  const counts = [["model_calls", "模型调用"], ["agent_iterations", "迭代"], ["context_compactions", "上下文压缩"]]
    .filter(([key]) => Number.isSafeInteger(diag?.[key]) && diag[key] > 0)
    .map(([key, label]) => `${label} ${diag[key]} 次`).join(" · ");
  return `${intent}｜${input}${reply ? ` → ${reply}` : ""}${toolHint}${counts ? `｜${counts}` : ""}`;
}

function actionToolEvidenceLabel(t) {
  const ev = t.evidence && Array.isArray(t.evidence.tool_evidence) ? t.evidence.tool_evidence : [];
  if (!ev.length) return "";
  return ev.slice(0, 4).map(x => `${x.tool || "tool"}:${(x.handler_returned ?? x.ok) ? "returned" : "handler_error"}`).join(", ");
}

function visibleTask(id) {
  return state.board.page?.tasks.find(task => task.id === Number(id)) ||
    (state.relatedTask?.id === Number(id) ? state.relatedTask : null);
}

function selectedItem() {
  const selected = state.selected;
  if (!selected) return null;
  if (selected.kind === "file") return { ...selected, item: findFile(state, selected.id) };
  if (selected.kind === "task") return { ...selected, item: visibleTask(selected.id) };
  if (selected.kind === "workerRun") return { ...selected, item: [...state.workerRuns, ...state.workerRunHistory].find(run => Number(run.id) === Number(selected.id)) };
  if (selected.kind === "schedule") return { ...selected, item: state.schedules.find(s => Number(s.id) === Number(selected.id)) };
  if (selected.kind === "worker") return { ...selected, item: state.workers.find(w => Number(w.id) === Number(selected.id)) };
  return null;
}

function taskParticipantText(task) {
  const labels = { collaborator: "协作", reviewer: "验收", watcher: "关注" };
  const groups = new Map();
  for (const participant of task?.participants || []) {
    const role = labels[participant.role] || "参与";
    const names = groups.get(role) || [];
    names.push(participant.user_name || `用户 #${participant.user_id}`);
    groups.set(role, names);
  }
  return [...groups.entries()].map(([role, names]) => `${role}：${names.join("、")}`).join("；");
}

function fmtAge(value) {
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return "未知";
  const seconds = Math.max(0, Math.floor((Date.now() - at.getTime()) / 1000));
  if (seconds < 60) return "刚刚";
  if (seconds < 3600) return `${Math.floor(seconds / 60)} 分钟前`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} 小时前`;
  return `${Math.floor(seconds / 86400)} 天前`;
}

function scheduleTitle(s) {
  return s.title || (s.source_kind ? "定时自动化" : truncate(s.message, 70)) || "提醒";
}

function scheduleTarget(s) {
  if (s.target === "_all") return "全体成员";
  if (s.target === "self") return s.receiver_name || "自己";
  return s.receiver_name || s.target || "";
}

function selectedFileList() {
  return [...state.selectedFiles.keys()].sort((a, b) => a - b);
}

function typeLabel(file) {
  const name = String(file.original_name || "").toLowerCase();
  if (/\.(pdf|docx?|odt|md|txt|rtf)$/.test(name)) return "文档";
  if (/\.(pptx?|odp|key)$/.test(name)) return "演示文稿";
  if (/\.(xlsx?|csv)$/.test(name)) return "表格";
  if (/\.(png|jpe?g|webp|heic)$/.test(name)) return "图片";
  if (/\.(zip|rar|7z)$/.test(name)) return "压缩包";
  return "文件";
}

function statusPill(status) {
  const [cls, label] = statusAppearance(status);
  return `<span class="pill ${cls}">${esc(label)}</span>`;
}

function logPill(level) {
  const cls = level === "ERROR" ? "red" : level === "WARN" ? "amber" : "green";
  return `<span class="pill ${cls}">${esc(level)}</span>`;
}

async function enter(token) {
  const owner = state;
  const telegram = tg && !token;
  const headers = telegram ? { "X-Telegram-Init-Data": tg.initData } : { Authorization: "Bearer " + token };
  const { data } = await requestJSON("/api/me", { headers, signal: owner.session.signal });
  if (state !== owner) return;
  if (!data.id) throw new Error("未读到成员信息，请检查服务地址。");
  useAccessToken = !telegram;
  if (token) storage.token = token;
  owner.me = data;
  owner.currentModel = data.current_model || "";
  owner.modelObservation = data.model_observation;
  owner.inbox = watchInbox(owner, api);
  owner.inbox.changes.addEventListener("change", () => {
    const count = root.querySelector(".home-overview [data-unread]");
    if (count) count.textContent = owner.me.unread_notifications;
  }, { signal: owner.session.signal });
  addLog("auth", "INFO", `登录 ${data.name}`);
  const params = new URLSearchParams(window.location.search);
  if (owner.route==="expenses") {
    const expense=Number(params.get("expense"));
    const month=params.get("month")||"";
    if (Number.isSafeInteger(expense) && expense>0 && /^\d{4}-\d{2}$/.test(month)) {
      Object.assign(owner.expenses,{open:expense,month,team:params.get("scope")==="team"});
    }
  }
  const id = Number(params.get("schedule"));
  if (owner.route === "schedules" && Number.isSafeInteger(id) && id > 0) owner.schedulePage = scheduleFilter(id);
  await loadRoute(owner.route, { taskID: params.get("task"), scope: taskScope(params), followups: params.get("followups") === "1", focus:Number(params.get("focus")) });
  const material=Number(params.get("material")), item=Number(params.get("item"));
  if(owner===state && owner.route==="command" && !owner.me.is_worker && Number.isSafeInteger(material) && material>0) openDayItem({kind:"material",id:material});
  else if(owner===state && owner.route==="command" && !owner.me.is_worker && Number.isSafeInteger(item) && item>0) openDayItem({kind:"custom",id:item});
}

async function loadRoute(route, { taskID, scope, message = "", followups = false, focus, question } = {}) {
  if (route === "expenses" && state.me?.is_worker) route = "command";
  state.controller.abort();
  const controller = state.controller = new AbortController();
  if (state.route !== route) {
    if (route !== "chat") state.chatScope = null;
    if (state.route === "expenses") state.expenses = newExpenses();
    const filter = state.route === "command" && route === "tasks" ? state.board.filter : "all";
    state.board = { ...newTaskBoard(), filter };
    state.boardMessage = "";
    if (route !== "schedules") {
      state.schedulePage = scheduleFilter();
      state.scheduleMessage = "";
    }
    state.relatedTask = null;
    state.selected = null;
  }
  const exact = route === "tasks" && Number.isSafeInteger(Number(taskID)) && Number(taskID) > 0;
  if (exact || (route === "tasks" && scope)) {
    state.board = exact ? { ...newTaskBoard(), query: `#${Number(taskID)}`, exact: Number(taskID) } : { ...newTaskBoard(), scope };
    state.boardMessage = message;
    state.relatedTask = null;
    state.selected = null;
  }
  state.search = null;
  state.route = route;
  syncBrowserLocation();
  state.notice = "";
  if (route === "model") state.ai = null;
  if (state.logsOpen) void loadActionLogs();
  state.loading = route !== "chat" && route !== "workspace";
  if (!state.loading) {
    renderApp(question);
    return;
  }
  renderApp();
  if (route === "command" || route === "tasks") watchTaskBoard(state, api, renderLiveBoard);
  try {
    if (route === "files") await settleLoads("文件中心", [loadDirectory(route), loadMaterials(), loadAdminData(["workers", "capabilities"])]);
    else if (route === "tasks") await settleLoads("工作中心", [
      loadBoardPage(state.board, false, api), loadSchedules("active"),
      loadAdminData(state.me.is_superadmin ? ["workerRuns", "workerRunHistory"] : ["capabilities"]),
    ]);
    else if (route === "expenses") await loadExpenses(state.expenses, api, controller.signal);
    else if (route === "schedules") await settleLoads("提醒与自动化", [loadSchedules()]);
    else if (route === "people") await settleLoads("成员目录", [loadDirectory(route), ...(!state.me.is_superadmin ? [loadAdminData(["capabilities"])] : [])]);
    else if (route === "workers") {
      await loadAdminData(["workers", "capabilities"]);
      if (!controller.signal.aborted) watchWorkerPage(controller.signal);
    }
    else if (route === "learning") await loadAdminData(["learning", "evals"]);
    else if (route === "model") await loadAdminData(["ai", "capabilities"]);
    else if (route === "ops") await loadAdminData(["ops", "workers", "capabilities"]);
    else await loadCommandData();
  } catch (err) {
    if (controller.signal.aborted) return;
    state.notice = err.message;
    addLog("ui", "ERROR", err.message);
  } finally {
    if (!controller.signal.aborted) {
      state.loading = false;
      ensureSelection();
      const home = route === "command" && root.querySelector(".home");
      if (home) {
        renderHomeDetails(home);
        if (state.notice) home.querySelector("[data-home-main]").insertAdjacentHTML("afterbegin",
          `<div class="result bad page-notice">${esc(state.notice)}</div>`);
        const shell = document.createElement("template");
        shell.innerHTML = shellMarkup();
        for (const selector of ["#main-nav", ".command-actions", "[data-worker-count]"]) {
          const next = shell.content.querySelector(selector);
          const current = root.querySelector(selector);
          if (current.innerHTML !== next.innerHTML) current.innerHTML = next.innerHTML;
        }
        updateModelDisplay();
        renderInspector();
      } else renderApp();
      if (route === "tasks" && !state.me.is_worker) {
        watchFollowups(state, api, !followups);
        if (followups) showFollowups(Number.isSafeInteger(focus)&&focus>0?focus:0);
      }
      if (exact && state.selected?.kind === "task") revealInspector();
      if (route === "schedules" && state.selected && state.schedulePage.query === `#${state.selected.id}`) revealInspector();
    }
  }
}

async function loadCommandData() {
  const parts = ["workerRuns", "workers", "decisions", "approvals", "ops"];
  if (!state.me?.is_superadmin) parts.push("capabilities");
  await settleLoads("控制中心", [loadMaterials(), loadBoardPage(state.board, true, api), loadSchedules("active"), loadAdminData(parts)]);
}

async function settleLoads(label, jobs) {
  const results = await Promise.allSettled(jobs);
  const failures = results.filter(x => x.status === "rejected").map(x => x.reason);
  if (!failures.length) return results;
  const first = failures[0] instanceof Error ? failures[0].message : String(failures[0]);
  const suffix = failures.length > 1 ? `（另有 ${failures.length - 1} 项失败）` : "";
  throw new Error(`${label}部分数据加载失败：${first}${suffix}`);
}

async function loadMaterials() {
  const owner = state;
  owner.materialPage = null;
  owner.materialPage = await readMaterials(api);
}

async function loadSchedules(status = "active") {
  const full = state.route === "schedules";
  const url = full ? schedulePath(state.schedulePage) : `/api/schedules?status=${encodeURIComponent(status)}&limit=8`;
  const { signal } = state.controller;
  const assign = data => {
    state.scheduleZone = data.timezone || "UTC";
    state.schedules = data.schedules || [];
    state.moreSchedules = !!data.has_more;
    if (full) state.schedulePage.more = state.moreSchedules;
  };
  const initial = await api(url, { signal });
  if (signal.aborted) return;
  assign(initial);
  watchSchedules(initial, () => api(url, { signal, quiet: true }), data => {
    const selected = state.selected?.kind === "schedule" && selectedItem()?.item;
    assign(data);
    state.scheduleMessage = "";
    // Keep task drafts, the search form and any open edit dialog intact.
    if (state.loading) return;
    if (selected && !selectedItem()?.item) {
      state.selected = null;
      if (full) state.scheduleMessage = `提醒 #${selected.id} 已移出当前列表，可切换到“全部”查看。`;
    }
    if (full) {
      const list = document.querySelector("#schedule-results");
      if (list) list.innerHTML = scheduleResults(state, renderScheduleRows(state.schedules), esc);
    } else {
      const box = document.querySelector("#schedule-overview");
      if (box) box.outerHTML = scheduleOverview(state.schedules);
    }
    if (selected && JSON.stringify(selected) !== JSON.stringify(selectedItem()?.item)) renderInspector();
  }, signal);
}

async function visitSchedules(page = scheduleFilter(), message = "") {
  state.schedulePage = page;
  state.scheduleMessage = message;
  state.selected = null;
  document.querySelector(".inspector-dialog")?.close();
  await loadRoute("schedules");
}

async function loadDirectory(route, page = state.directory[route]) {
  const owner = state;
  const result = await readDirectory(route, page, api);
  owner.directory[route] = result.page;
  if (route === "files") {
    owner.files = result.files;
    owner.fileIntakes = result.intakes;
  } else owner.users = result.users;
}

async function changeDirectory(page) {
  const owner = state;
  const { route, controller } = owner;
  const region = document.querySelector("#directory-search")?.closest("section");
  if (!region || (route === "files" && owner.uploads?.pending) || region.getAttribute("aria-busy") === "true") return;
  region.setAttribute("aria-busy", "true");
  region.inert = true;
  try {
    await loadDirectory(route, page);
    if (controller.signal.aborted) return;
    owner.selected = null;
    owner.actionResult = owner.notice = "";
    ensureSelection();
    renderContent();
    renderInspector();
    const search = document.querySelector("#directory-search");
    search?.focus({ preventScroll: true });
    if (search?.getBoundingClientRect().top < 0) search.scrollIntoView({ block: "center" });
  } catch (err) {
    if (controller.signal.aborted) return;
    owner.notice = err.message;
    renderContent();
  } finally {
    region.inert = false;
    region.removeAttribute("aria-busy");
  }
}

async function loadActionLogs() {
  const owner = state;
  const version = ++owner.logVersion;
  try {
    const data = await api(`/api/admin/action-turns${owner.me?.is_superadmin ? "?scope=all" : ""}`);
    if (owner !== state || version !== owner.logVersion || !owner.logsOpen) return;
    owner.actionTurns = data.turns || [];
    owner.moreActionTurns = !!data.has_more;
    renderLogsOnly();
  } catch (err) {
    if (owner === state && version === owner.logVersion && err.name !== "AbortError") addLog("action", "WARN", err.message);
  }
}

const workerPageURL = "/api/admin/workers?downloads=1&activity=1";

function setWorkerData(data) {
  state.workers = data.workers || [];
  state.workerRoutes = data.model_routes || null;
  if (data.downloads) state.workerFiles = data.downloads;
  if (state.route === "workers" && state.workerRoutes?.builtin?.model) state.currentModel = state.workerRoutes.builtin.model;
  state.workersLoaded = true;
}

// Refresh only the visible worker panel. Keep downloads, binding dialogs,
// keyboard focus and any expanded capability details in place.
function watchWorkerPage(signal) {
  let timer, busy = false;
  function schedule() {
    clearTimeout(timer);
    if (!signal.aborted && !document.hidden && !busy) timer = setTimeout(refresh, 30000);
  }
  async function refresh() {
    clearTimeout(timer);
    if (busy || signal.aborted || document.hidden) return;
    busy = true;
    try {
      const data = await api(workerPageURL, { signal, quiet: true });
      const list = document.querySelector("#worker-list");
      if (signal.aborted || !list) return;
      setWorkerData(data);
      const focusID = list.contains(document.activeElement) && document.activeElement.dataset.id;
      const previousSelection = state.selected?.id;
      const heading = document.querySelector("[data-worker-count]");
      if (heading) heading.textContent = workerCount();
      const routes = document.querySelector("[data-worker-routes]");
      if (routes) routes.innerHTML = workerRoutes(state.workerRoutes, esc);
      updateModelDisplay();
      ensureSelection();
      list.innerHTML = workerList();
      if (focusID) list.querySelector(`[data-id="${Number(focusID)}"]`)?.focus({ preventScroll: true });
      const inspector = document.querySelector("#inspector .inspector-body");
      const worker = selectedItem()?.item;
      if (!worker || !inspector || state.selected.id !== previousSelection) renderInspector();
      else {
        const open = inspector.querySelector(".worker-capabilities")?.open;
        const focus = inspector.contains(document.activeElement) ? document.activeElement : null;
        inspector.innerHTML = workerInspector(worker);
        if (open) inspector.querySelector(".worker-capabilities")?.setAttribute("open", "");
        if (focus) {
          const selector = focus.matches("summary") ? ".worker-capabilities summary" :
            `[data-action="${CSS.escape(focus.dataset.action || "")}"]`;
          const target = inspector.querySelector(selector) || document.querySelector("#inspector .inspector-close");
          target?.focus({ preventScroll: true });
        }
      }
    } catch {
      if (!signal.aborted) {
        const heading = document.querySelector("[data-worker-count]");
        if (heading) heading.textContent = "AI 员工 · 待刷新";
      }
    } finally {
      busy = false;
      schedule();
    }
  }
  signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
  document.addEventListener("visibilitychange", refresh, { signal });
  schedule();
}

async function loadAdminData(parts) {
  const jobs = [];
  if (state.me?.is_superadmin && parts.includes("workerRuns")) {
    jobs.push(api("/api/admin/worker-runs?scope=queue").then(d => { state.workerRuns = d.runs || []; state.moreWorkerRuns = !!d.has_more; }));
  }
  if (state.me?.is_superadmin && parts.includes("workerRunHistory")) {
    jobs.push(api("/api/admin/worker-runs?scope=history").then(d => { state.workerRunHistory = d.runs || []; state.moreWorkerRunHistory = !!d.has_more; }));
  }
  if (parts.includes("workers")) jobs.push(api(state.route === "workers" ? workerPageURL : "/api/admin/workers").then(setWorkerData));
  if (parts.includes("capabilities")) jobs.push(api("/api/admin/capabilities").then(d => { state.capabilities = d.capabilities || []; }));
  if (parts.includes("decisions")) jobs.push(api("/api/admin/decisions").then(d => { state.decisions = d.decisions || []; state.moreDecisions = !!d.has_more; }));
  if (state.me?.is_superadmin && parts.includes("approvals")) jobs.push(api("/api/admin/approvals").then(d => { state.approvals = d.approvals || []; state.moreApprovals = !!d.has_more; }));
  if (state.me?.is_superadmin && parts.includes("ops")) jobs.push(api("/api/admin/ops").then(d => { state.ops = d; state.currentModel = d.current_model || ""; state.modelObservation = d.model_observation; }));
  if (state.me?.is_superadmin && parts.includes("ai")) jobs.push(api("/api/admin/ai-settings").then(d => { state.ai = d; state.currentModel = d.current_model || ""; state.modelObservation = d.model_observation; }));
  if (state.me?.is_superadmin && parts.includes("learning")) {
    jobs.push(api("/api/admin/learning").then(d => { state.learning = d; }));
    const page = state.practices;
    jobs.push(api(practicePath(page)).then(d => {
      if (page === state.practices) state.practices = { ...page, ...d };
    }));
  }
	if (state.me?.is_superadmin && parts.includes("evals")) jobs.push(api("/api/admin/evals").then(d => { state.evals = d; }));
  await settleLoads("管理数据", jobs);
}

async function runEvals(caseID=0, options={}) {
  const owner=state;
  if(owner.evaluating)return;
  owner.evaluating=true;
  setResult(options.compare?"正在运行两组独立评测…":caseID?"正在运行所选案例…":"正在评测启用的案例…");
  renderApp();
  try {
    const {runs=[]}=await api("/api/admin/evals/run",{method:"POST",body:JSON.stringify({case_id:Number(caseID),...options})});
    if(state!==owner)return;
    const passed=runs.filter(r=>r.status==="passed").length;
    setResult(`本次 ${runs.length} 组评测，${passed} 组通过。${options.compare?"结果详见下方对照，线上设置未改变。":""}`, passed===runs.length);
    if(state.route==="learning")await loadAdminData(["evals"]);
  }catch(err){
    if(state===owner)setResult(err.message,false);
  }finally{
    owner.evaluating=false;
    if(state===owner&&state.route==="learning")renderApp();
  }
}

async function runMaintenance(mode) {
	if (mode === "apply" && !window.confirm("立即执行所有到期数据维护？业务事实与审计事实不会被自动删除。")) return;
	try {
		setResult(mode === "apply" ? "正在执行数据维护…" : "正在检查可回收数据…");
		renderApp();
		const data = await api("/api/admin/maintenance/run", { method: "POST", body: JSON.stringify({ mode }) });
		const runs = data.runs || [];
		const inspected = runs.reduce((sum, run) => sum + Number(run.report?.inspected || 0), 0);
		const reclaimed = runs.reduce((sum, run) => sum + Number(run.report?.reclaimed || 0), 0);
		setResult(mode === "apply" ? `维护完成：回收 ${reclaimed} 项。` : `检查完成：发现 ${inspected} 项可回收数据。`);
		await loadAdminData(["ops"]);
	} catch (err) {
		setResult(err.message, false);
	}
	renderApp();
}

async function performGlobalSearch(query) {
  query = String(query || "").trim();
  if (!query) {
    if (state.search) await loadRoute(state.route);
    else showSearch(false);
    return;
  }
  state.controller.abort();
  const controller = state.controller = new AbortController();
  state.notice = "";
  state.search = { query };
  state.loading = true;
  renderApp();
  try {
    const data = await api(`/api/search?q=${encodeURIComponent(query)}`);
    if (controller.signal.aborted) return;
    state.search = { query: data.query || query, resources: data.resources || [], users: data.users || [] };
  } catch (err) {
    if (controller.signal.aborted) return;
    state.notice = err.message;
    state.search = { query, resources: [], users: [] };
  } finally {
    if (!controller.signal.aborted) {
      state.loading = false;
      renderApp();
    }
  }
}

function canUseTool(name) {
  return !!state.me?.is_superadmin || state.capabilities.some(c => c.name === name && c.available);
}

function canStartWorkflow() {
  return canUseTool("start_workflow");
}

function ensureSelection() {
  const selected = selectedItem();
	const allowed = {
		command: new Set(["file", "task", "workerRun", "schedule", "worker"]),
		schedules: new Set(["schedule"]),
		files: new Set(["file"]), tasks: new Set(["task", "workerRun", "schedule"]),
		workers: new Set(["worker", "workerRun"]),
	};
	const allowedKinds = allowed[state.route];
	if (selected?.item && allowedKinds?.has(selected.kind)) return;
	state.selected = null;
	if (state.route === "files" && state.files.length) {
    state.selected = { kind: "file", id: state.files[0].id };
  } else if (state.route === "tasks" && state.board.page?.tasks.length) {
    state.selected = { kind: "task", id: state.board.page.tasks[0].id };
	} else if (state.route === "schedules" && state.schedules.length) {
    state.selected = { kind: "schedule", id: state.schedules[0].id };
	} else if (state.route === "workers" && state.workers.length) {
		state.selected = { kind: "worker", id: state.workers[0].id };
  }
}

function setResult(text, ok = true) {
  state.actionResult = text;
  state.actionOK = ok;
}

async function invokeTool(name, args, key) {
  return api(`/api/tools/${encodeURIComponent(name)}`, {
    method: "POST",
    headers: key ? { "Idempotency-Key": key } : {},
    body: JSON.stringify(args || {}),
  });
}

async function adjustDispatch(btn) {
  const zone = btn.closest("#inspector [data-dispatch-zone]");
  const owner = state, board = state.board, signal = state.controller.signal;
  const { id, version, control: action } = btn.dataset;
  const target = visibleTask(id)?.execution;
  if (!zone || btn.disabled || owner.selected?.kind !== "task" || Number(owner.selected.id) !== Number(id) ||
      !target?.dispatch_actions?.includes(action) || target.dispatch_version !== version) return;
  for (const button of zone.querySelectorAll("button")) button.disabled = true;
  let message = "";
  try {
    await sendDispatch(api, { id, action, version, signal });
  } catch (err) {
    message = err.message || "请刷新核对派发结果。";
  }
  if (signal.aborted || owner !== state || board !== state.board) return;
  const previous = board.page;
  // Re-read even after a lost receipt. Never resubmit or clear a task draft.
  const linked = !previous?.tasks.some(task => task.id === Number(id));
  const fresh = linked ? { ...newTaskBoard(), query: `#${id}`, exact: true } : { ...board };
  const versionBeforeRead = board.version;
  await loadBoardPage(fresh, !linked && owner.route === "command", path => api(path, { quiet: true, signal }));
  if (signal.aborted || owner !== state || board !== state.board || versionBeforeRead !== board.version) return;
  if (fresh.page) {
    if (linked) {
      if (owner.selected?.kind !== "task" || Number(owner.selected.id) !== Number(id)) return;
      owner.relatedTask = fresh.page.tasks.find(task => task.id === Number(id)) || null;
      syncWorkerQueue(fresh.page.tasks);
      refreshTaskDetail(Number(id), owner.relatedTask);
    } else {
      Object.assign(board, fresh);
      renderLiveBoard(previous);
    }
    // A failed POST may leave the same version on screen. Only a successful
    // read authorizes the next manual attempt, never an automatic resend.
    const current = visibleTask(id);
    if (zone.isConnected && current?.execution?.dispatch_version === version) zone.innerHTML = dispatchHTML(current, esc);
  } else {
    message = "暂时无法确认派发结果，请刷新任务。";
  }
  if (Number(state.selected?.id) !== Number(id) || state.selected?.kind !== "task") return;
  const feedback = document.querySelector("#inspector [data-dispatch-feedback]");
  if (feedback) {
    feedback.textContent = message;
    if (!fresh.page) {
      const refresh = document.createElement("button");
      refresh.type = "button";
      refresh.className = "btn";
      refresh.dataset.action = "refresh-task";
      refresh.textContent = "刷新任务";
      feedback.append(refresh);
    }
  }
}

async function runTaskAction(action, taskID, revision) {
  const owner = state;
  const { signal } = owner.controller;
  const draft = taskDraft(owner, taskID, invokeTool);
  if (draft.pending) return;
  const panel = document.querySelector(".task-actions");
  const current = () => owner === state && !signal.aborted && panel === document.querySelector(".task-actions");
  const feedback = (message, error = true) => {
    if (!current()) return;
    const el = document.querySelector("#task-feedback");
    if (el) {
      el.textContent = message;
      el.hidden = false;
      el.className = error ? "result bad" : "result";
      el.scrollIntoView?.({ block: "nearest" });
    }
  };
  draft.pending = true;
  if (panel) panel.disabled = true;
  try {
    const [name, args] = actionInput(action, taskID, revision, draft.values, draft.files?.items.length);
    if (args.status === "done" && draft.files?.items.length) {
      args.file_ids = await sendBatch(draft.files, api, signal, message => feedback(message, false));
      if (!current()) return;
    }
    feedback("正在保存…", false);
    const data = await draft.send(name, args);
    if (owner !== state) return;
    if (action === "save-progress" || action === "start-task") {
      if (action === "save-progress") delete draft.values.note;
      draft.revision = data.data?.revision;
    } else owner.taskDrafts.delete(Number(taskID));
    addLog("task", "INFO", `${name} #${taskID}`);
    if (!current()) return;
    const message = data.result || "操作已完成。";
    setResult(message);
    owner.boardMessage = `#${taskID} · ${message}`;
    owner.relatedTask = null;
    const dialog = document.querySelector(".inspector-dialog");
    dialog?.close();
    draft.pending = false;
    const refresh = loadRoute(owner.route);
    const updated = owner.controller;
    await refresh;
    if (dialog && !updated.signal.aborted && owner.selected?.kind === "task" &&
        Number(owner.selected.id) === Number(taskID) && ["start-task", "save-progress"].includes(action)) {
      revealInspector();
    }
  } catch (err) {
    const saved = draft.files?.items.length && draft.files.items.every(item => item.id);
    feedback(err.message + (saved ? " 已上传的文件仍在文件中心，重试将复用它们。" : ""));
    if (current() && ["revision_conflict", "not_editable", "not_reviewable"].includes(err.type)) {
      document.querySelector("#task-feedback")?.insertAdjacentHTML("beforeend",
        '<button type="button" class="btn" data-action="refresh-task">刷新任务</button>');
    }
  } finally {
    draft.pending = false;
    if (panel) panel.disabled = false;
    // The user may have moved away and selected the task again during a write.
    const active = document.querySelector(".task-actions");
    if (owner === state && active && active !== panel && Number(active.dataset.id) === Number(taskID)) {
      active.disabled = false;
      if (owner.taskDrafts.get(Number(taskID)) !== draft || Number(active.dataset.revision) !== draft.revision) {
        const feedback = active.querySelector("#task-feedback");
        feedback.hidden = false;
        feedback.innerHTML = '<button type="button" class="btn" data-action="refresh-task">刷新任务查看操作结果</button>';
      }
    }
  }
}

async function uploadFiles() {
  const owner = state;
  const { signal } = owner.controller;
  const batch = owner.uploads;
  const status = document.querySelector("#upload-feedback");
  if (batch?.pending || owner.workflowPending) return;
  if (!batch?.items.length) {
    status.textContent = "请选择文件。";
    return;
  }
  const input = document.querySelector("#fileInput");
  const button = document.querySelector('[data-action="upload-files"]');
  batch.pending = input.disabled = button.disabled = true;
  status.className = "result";
  button.textContent = "上传中…";
  const progress = text => { status.textContent = text; };
  try {
    const ids = await sendBatch(batch, api, signal, progress);
    if (owner !== state || signal.aborted) return;
    owner.uploads = null;
    owner.selectedFiles.clear();
    const message = `已上传 ${ids.length} 个文件。`;
    try {
      if (owner.route !== "files") return;
      await Promise.all([loadDirectory("files", newDirectory()), loadMaterials()]);
      const added = ids.map((id, index) => owner.files.find(f => f.id === id) || {
        id, original_name: batch.items[index].file.name, size_bytes: batch.items[index].file.size,
      });
      if (canStartWorkflow()) setFileSelection(owner.selectedFiles, added, true);
      owner.selected = { kind: "file", id: ids[0] };
      setResult(message);
    } catch {
      if (signal.aborted) return;
      setResult(message + "刷新列表失败，请稍后刷新。", false);
    }
  } catch (err) {
    if (signal.aborted) return;
    setResult(err.message, false);
  } finally {
    batch.pending = input.disabled = button.disabled = false;
  }
  if (!signal.aborted) renderApp();
}

async function downloadFile(id, button, noticeID = 0) {
  const file = findFile(state, id);
  const path = noticeID ? `/api/inbox/${noticeID}/file` : `/api/files/${id}`;
  return downloadResource(path, button.dataset.filename || file?.original_name || `file-${id}`, button);
}

async function downloadResource(path, filename, button) {
  const owner = state;
  const { signal } = owner.controller;
  const headers = {};
  if (tg && !useAccessToken) headers["X-Telegram-Init-Data"] = tg.initData;
  else headers.Authorization = "Bearer " + storage.token;
  const target = button.closest(".task-activity, .inbox-dialog, .ex-dialog, .expenses")?.querySelector("[role=alert]");
  if (target) target.textContent = "";
  button.disabled = true;
  const controller = new AbortController();
  const abort = () => controller.abort();
  signal.addEventListener("abort", abort, { once: true });
  const timer = setTimeout(abort, 600000);
  try {
    const res = await fetch(path, { headers, signal: controller.signal, redirect: "error", cache: "no-store" });
    if (signal.aborted) return;
    addLog("http", res.ok ? "INFO" : "WARN", `GET ${path}`, String(res.status));
    if (res.status === 401) {
      leaveSession("登录凭据无效或已过期，请重新登录。");
      return;
    }
    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      throw new Error(data.error || `下载失败（HTTP ${res.status}）。`);
    }
    const blob = await res.blob();
    if (signal.aborted) return;
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 30000);
  } catch (err) {
    if (signal.aborted) return;
    const message = controller.signal.aborted ? "下载超时，请重试。" :
      err instanceof TypeError ? "下载失败，请检查网络后重试。" : err.message;
    if (target) target.textContent = message;
    else {
      setResult(message, false);
      renderApp();
    }
  } finally {
    signal.removeEventListener("abort", abort);
    clearTimeout(timer);
    button.disabled = false;
  }
}

function workflowFeedback(message) {
  setResult(message, false);
  const result = document.querySelector(state.route === "ops" ? ".upgrade-form .result" : "#inspector .result");
  if (result) {
    const panel = result.closest?.(".upgrade-section");
    if (panel) panel.open = true;
    result.textContent = message;
    result.className = "result bad";
    result.setAttribute("role", "alert");
  }
}

async function submitWorkflow(name, args, fallback) {
  const owner = state;
  if (owner.workflowPending) return;
  const route = owner.route;
  const button = document.querySelector(route === "ops" ? '.upgrade-form [data-action="start-upgrade"]' : '#inspector [data-action^="start-"]');
  const body = JSON.stringify({ name, args });
  const previous = owner.workflowRetries.get(name);
  const key = previous?.body === body ? previous.key : newRequestID();
  owner.workflowRetries.set(name, { body, key });
  owner.workflowPending = true;
  const form = document.querySelector(".material-form");
  if (form) form.disabled = true;
  if (button) button.disabled = true;
  try {
    const data = await api("/api/admin/workflows/start", {
      method: "POST", body, headers: { "Idempotency-Key": key },
    });
    if (owner !== state) return;
    const ok = data.status === "accepted";
    if (data.status) owner.workflowRetries.delete(name);
    if (ok && name === "material_intake") {
      for (const id of args.file_ids) owner.selectedFiles.delete(id);
      owner.materialDraft = { instruction: "", title: "整理公司资料", worker: "" };
    }
    addLog("workflow", ok ? "INFO" : "WARN", `${name} ${ok ? "已受理" : "未执行"}`);
    if (route !== state.route) return;
    if (!ok) {
      workflowFeedback(data.result || "未收到受理回执，请先刷新核对。");
      return;
    }
    const message = data.result || fallback;
    setResult(message);
    if (route === "command") owner.boardMessage = message;
    document.querySelector(".inspector-dialog")?.close();
    const taskID = data.data?.task_id;
    if (taskID) await loadRoute("tasks", { taskID, message });
    else await loadRoute(route);
  } catch (err) {
    if (owner === state && route === state.route) workflowFeedback(err.message);
  } finally {
    owner.workflowPending = false;
    if (form) form.disabled = false;
    const current = document.querySelector(".material-form");
    if (owner === state && current && current !== form) current.disabled = false;
    if (button) button.disabled = false;
  }
}

async function startMaterial() {
  if (!canStartWorkflow()) return workflowFeedback("需要 AI 员工管理权限。");
  const ids = selectedFileList();
  const instruction = document.querySelector("#materialInstruction")?.value.trim() || "";
  const workerID = Number(document.querySelector("#materialWorker")?.value || 0);
  const title = document.querySelector("#materialTitle")?.value.trim() || "";
  if (!ids.length || !instruction) return workflowFeedback("请选择文件并填写整理目标。");
  if (!workerID && !state.workers.some(w => w.status === "active" && w.owner_id === state.me.id)) {
    return workflowFeedback("你名下没有可用的 AI 员工，请选择一位员工。");
  }
  await submitWorkflow("material_intake", {
    file_ids: ids, instruction, worker_id: workerID || undefined, title: title || undefined,
  }, "已启动资料分析。");
}

async function startUpgrade() {
  if (!state.me?.is_superadmin) return workflowFeedback("需要超级管理员权限。");
  if (!document.querySelector("#upgradeConfirm")?.checked) return workflowFeedback("请先勾选确认。");
  await submitWorkflow("nbco_upgrade", {
    ref: document.querySelector("#upgradeRef")?.value.trim() || "origin/main",
    repo_dir: document.querySelector("#upgradeRepo")?.value.trim() || undefined,
    worker_id: Number(document.querySelector("#upgradeWorker")?.value || 0) || undefined,
    title: document.querySelector("#upgradeTitle")?.value.trim() || undefined,
    confirm: true,
  }, "已创建升级任务。");
}

function updateModelDisplay(error) {
  const status = document.querySelector("[data-model-status]");
  const indicator = modelIndicator(state);
  status?.closest("summary")?.setAttribute("aria-label", `运行状态与外观 · ${indicator.label}`);
  if (status) status.innerHTML = `<span class="dot ${indicator.color}"></span>${indicator.label}`;
  const mobile = document.querySelector(".mobile-status");
  if (mobile) mobile.textContent = indicator.label;
  const name = document.querySelector(".status-model-name");
  if (name) {
    name.textContent = shortModel(state.currentModel || "未设置");
    name.parentElement.title = `模型管理 · ${state.currentModel || "未设置"}`;
  }
  const report = document.querySelector("#model-report");
  if (report) report.innerHTML = modelReport(state, { esc, fmtTime }, error);
  for (const button of document.querySelectorAll('[data-action="test-model"], [data-action="apply-model"]')) {
    button.disabled = state.testingModel || state.savingModel || (button.dataset.action === "test-model" && !state.ai?.current_model);
  }
}

async function applyModel() {
  const owner = state;
  const button = document.querySelector('[data-action="apply-model"]');
  const select = document.querySelector("#modelSelect");
  const stream = document.querySelector("#streamReasoning");
  if (!owner.me?.is_superadmin || owner.testingModel || owner.savingModel || !owner.ai || !button || button.disabled || !select || !stream) return;
  const patch = {};
  if (select.value !== (owner.ai.runtime_model || "")) patch.model = select.value;
  if (stream.checked !== owner.ai.stream_reasoning) patch.stream_reasoning = stream.checked;
  function feedback(message, ok) {
    setResult(message, ok);
    const box = document.querySelector("#model-feedback");
    if (box) box.innerHTML = actionResult();
  }
  if (!Object.keys(patch).length) {
    feedback("设置没有变化。", true);
    return;
  }
  owner.savingModel = true;
  const test = document.querySelector('[data-action="test-model"]');
  if (test) test.disabled = true;
  button.disabled = true;
  try {
    const updated = await api("/api/admin/ai-settings", {method: "POST", body: JSON.stringify(patch)});
    if (state !== owner) return;
    owner.currentModel = updated.current_model || "";
    owner.modelObservation = updated.model_observation;
    if (owner.route !== "model") return;
    owner.ai = updated;
    setResult(`已保存，当前模型为 ${owner.currentModel}。`);
    addLog("ai", "INFO", "模型设置已更新");
  } catch (err) {
    if (owner === state && owner.route === "model") feedback(err.message, false);
    return;
  } finally {
    owner.savingModel = false;
    button.disabled = false;
    if (test) test.disabled = !owner.ai?.current_model;
    if (owner === state && button.isConnected === false) updateModelDisplay();
  }
  renderApp();
}

function routeFromAction(action) {
  switch (action) {
  case "go-files":
    return "files";
  default:
    return "";
  }
}

function revealInspector() {
  const inspector = document.querySelector("#inspector");
  if (!inspector?.hasChildNodes()) return;
  inspector.scrollTop = 0;
  if ((state.route !== "command" && !window.matchMedia("(max-width: 860px)").matches) || inspector.closest("dialog[open]")) return;
  const dialog = document.createElement("dialog");
  if (typeof dialog.showModal !== "function") {
    inspector.classList.add("inspector-inline");
    inspector.scrollIntoView({ block: "start" });
    return;
  }
  dialog.className = "inspector-dialog";
  dialog.setAttribute("aria-label", inspector.querySelector("h2")?.textContent || "详情");
  inspector.before(dialog);
  dialog.append(inspector);
  const owner = state;
  const controller = state.controller;
  dialog.addEventListener("close", () => {
    dialog.replaceWith(inspector);
    if (owner !== state || controller.signal.aborted || !inspector.isConnected || state.route !== "command") return;
    state.selected = null;
    inspector.replaceChildren();
    for (const row of root.querySelectorAll("[data-select-kind]")) {
      if (row.matches("button")) row.setAttribute("aria-pressed", "false");
      else row.classList.remove("selected");
    }
  }, { once: true });
  dialog.addEventListener("click", event => { if (event.target === dialog) dialog.close(); });
  dialog.showModal();
}

async function selectRow(row) {
  const selected = state.selected = { kind: row.dataset.selectKind, id: row.dataset.id };
  const controller = state.controller;
  state.actionResult = "";
  // A linked material may refer to a task outside the currently displayed page.
  if (selected.kind === "task" && !visibleTask(selected.id)) {
    const lookup = { ...newTaskBoard(), query: `#${selected.id}` };
    for (const filter of ["all", "history"]) {
      lookup.filter = filter;
      await loadBoardPage(lookup, false, api);
      if (controller.signal.aborted || state.selected !== selected) return;
      state.relatedTask = lookup.page?.tasks.find(t => t.id === Number(selected.id));
      if (state.relatedTask || lookup.error) break;
    }
    if (!state.relatedTask) {
      state.notice = lookup.error || "当前没有可查看的关联任务。";
      state.selected = null;
      renderContent();
      renderInspector();
      return;
    }
  }
  for (const item of document.querySelectorAll("[data-select-kind]")) {
    const active = item.dataset.selectKind === selected.kind && item.dataset.id === selected.id;
    if (item.matches("button")) item.setAttribute("aria-pressed", String(active));
    else item.classList.toggle("selected", active);
  }
  renderInspector();
  revealInspector();
}

function focusBoardFilter(container) {
  const button = container.querySelector('[data-board-filter][aria-pressed="true"]');
  const target = button?.getClientRects().length ? button : container.querySelector("[data-more-filters]");
  target?.focus({ preventScroll: true });
}

async function changeBoard(patch) {
  let section = document.querySelector("#task-board");
  if (!section) return;
  const board = state.board;
  const scoped = !!(board.exact || board.scope);
  Object.assign(board, { offset: 0, exact: 0 }, patch);
  syncBrowserLocation();
  state.boardMessage = "";
  state.actionResult = "";
  state.relatedTask = null;
  section.setAttribute("aria-busy", "true");
  const current = await loadBoardPage(board, state.route === "command", api);
  if (!current || state.board !== board || !section.isConnected) return;
  state.selected = null;
  ensureSelection();
  section.setAttribute("aria-busy", "false");
  if (scoped && !board.exact && !board.scope && state.route === "tasks") {
    renderContent();
    section = document.querySelector("#task-board");
  } else section.innerHTML = boardHTML();
  renderInspector();
  document.querySelector("#inspector").scrollTop = 0;
  focusBoardFilter(section);
  if (section.getBoundingClientRect().top < 0) section.scrollIntoView({ block: "start" });
}

onShellEvent("submit", event => {
  if (event.target.id === "assistant-start") {
    event.preventDefault();
    if (state.route !== "command" || !event.target.isConnected) return;
    const question = goalRequest(state.homeMode, event.target.elements.goal.value);
    if (!question) return;
    state.homeDraft = "";
    state.homeMode = "chat";
    state.chatDraft = question;
    void loadRoute("chat", { question });
    return;
  }
  if (event.target.id === "schedule-search") {
    event.preventDefault();
    const values = new FormData(event.target);
    void visitSchedules({ ...scheduleFilter(), query: values.get("q").trim(), status: values.get("status") });
    return;
  }
  if (event.target.id === "directory-search") {
    event.preventDefault();
    const values = new FormData(event.target);
    values.set("q", values.get("q").trim());
    void changeDirectory(newDirectory(Object.fromEntries(values)));
    return;
  }
  if (event.target.id !== "board-search") return;
  event.preventDefault();
  const values = new FormData(event.target);
  changeBoard({ query: values.get("q").trim(), role: values.get("role") });
});

function selectUploads(input, clear = false, files = clear ? [] : input.files) {
  if (input.id === "fileInput") {
    if (state.uploads?.pending) return;
    state.uploads = files.length ? uploadBatch(files) : null;
    document.querySelector("#upload-selection").innerHTML = fileSummary(state.uploads, esc, fmtBytes, "clear-upload");
    const upload = document.querySelector('[data-action="upload-files"]');
    upload.hidden = !files.length;
    upload.innerHTML = icon("upload") + "确认上传";
    const status = document.querySelector("#upload-feedback");
    status.className = "result";
    status.textContent = files.length ? `已选择 ${files.length} 个文件，请确认后上传。` : "";
    state.actionResult = "";
  } else {
    const panel = input.closest(".task-actions");
    const draft = taskDraft(state, panel.dataset.id, invokeTool);
    if (draft.pending) return;
    const feedback = document.querySelector("#task-feedback");
    try {
      draft.files = files.length ? uploadBatch(files, { limit: 10, purpose: "task_delivery" }) : null;
      draft.revision = Number(panel.dataset.revision);
      feedback.hidden = true;
    } catch (err) {
      draft.files = null;
      feedback.textContent = err.message;
      feedback.className = "result bad";
      feedback.hidden = false;
    }
    document.querySelector("#delivery-summary").innerHTML = fileSummary(draft.files, esc, fmtBytes);
  }
  // The file list above is authoritative, including after a row change.
  input.value = "";
}

// Dropping a file only stages it. The same explicit, retryable upload serves both pickers.
for (const type of ["dragover", "dragleave", "drop"]) {
  root.addEventListener(type, event => {
    const zone = event.target.closest?.(".drop-zone");
    if (!zone) return;
    if (type === "dragleave") {
      if (!zone.contains(event.relatedTarget)) zone.classList.remove("dragging");
      return;
    }
    event.preventDefault();
    const input = zone.querySelector("input");
    const data = event.dataTransfer;
    if (type === "dragover") {
      if (!input.disabled && data?.types.includes("Files")) zone.classList.add("dragging");
      return;
    }
    zone.classList.remove("dragging");
    if (!input.disabled && data?.files.length) selectUploads(input, false, data.files);
  });
}

onShellEvent("toggle", event => {
  if (event.target.open && event.target.matches?.(".task-activity")) {
    void loadActivity(event.target, api, { esc, fmtBytes, fmtTime, icon });
  }
}, true);

onShellEvent("input", event => {
  if (event.target.id === "capability-query") {
    state.capabilityQuery = event.target.value;
    const results = document.querySelector("#capability-results");
    if (results) {
      results.innerHTML = renderCapabilityRows(state.capabilityQuery);
      labelTables(results);
    }
  }
  if (event.target.dataset.material) state.materialDraft[event.target.dataset.material] = event.target.value;
});

onShellEvent("change", event => {
  if (event.target.matches(".system-info [data-solid-toggle]")) {
    setAppearance(document.documentElement, "data-solid", event.target.checked);
    return;
  }
  if (event.target.matches(".system-info .scenery input:checked")) {
    setAppearance(document.documentElement, "data-prism", event.target.value === "prism");
    return;
  }
  if (event.target.matches("[data-more-filters]") && event.target.value) {
    void changeBoard({ filter: event.target.value });
    return;
  }
  if (event.target.form?.id === "schedule-search" && event.target.name === "status") {
    event.target.form.requestSubmit();
    return;
  }
  if (event.target.form?.id === "directory-search") {
    if (event.target.tagName === "SELECT") event.target.form.requestSubmit();
    return;
  }
  if (["fileInput", "taskFiles"].includes(event.target.id)) selectUploads(event.target);
  if (event.target.form?.id === "board-search" && event.target.name === "role") {
    changeBoard({ role: event.target.value, query: event.target.form.elements.q.value.trim(), filter: "all" });
  }
});

onShellEvent("click", async event => {
  // Changing the host route destroys the live SDK connection.
  if (ihtmlWorkspace?.chat?.busy && event.target.closest("[data-route], [data-open-page], [data-action=refresh], [data-action=new-topic]")) {
    event.preventDefault();
    const note = (state.assistantPanel || root).querySelector("[data-draft-status]");
    if (note) note.textContent = "助手还在处理。请等本轮完成，或先停止再切换。";
    return;
  }
  const pageLink = event.target.closest(".page-shelf [data-open-page], [data-created-pages] [data-open-page]");
  if (pageLink) {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const page = normalizeWorkspacePage(pageLink.dataset.openPage);
    if (!page) return;
    pageLink.closest("dialog")?.close();
    if (state.route === "workspace" && ihtmlWorkspace) {
      ihtmlWorkspace.nav.go(page);
      return;
    }
    state.workspacePage = page;
    await loadRoute("workspace");
    return;
  }
  const routeBtn = event.target.closest("[data-route]");
  if (routeBtn) {
    state.actionResult = "";
		state.search = null;
    await loadRoute(routeBtn.dataset.route);
    return;
  }
  const ev=event.target.closest("[data-eval]");
  if(ev && state.route==="learning" && state.me.is_superadmin){
    const signal=state.controller.signal;
    evalAction(ev.dataset,state.evals,{api,invoke:invokeTool,esc,signal,run:runEvals,done:message=>{
      if(signal.aborted)return;
      setResult(message);
      void loadRoute("learning");
    }});
    return;
  }
  const learning = event.target.closest("[data-learning-tab],[data-practice-status],[data-practice-offset],[data-practice],[data-learning-candidate]");
  if (learning && state.route === "learning" && state.me.is_superadmin) {
    const data = learning.dataset;
    state.actionResult = "";
    if (data.learningTab) {
      state.learningTab = data.learningTab;
      renderContent();
      renderInspector();
      document.querySelector(`[data-learning-tab="${data.learningTab}"]`)?.focus();
      return;
    }
    if ("practiceStatus" in data || "practiceOffset" in data) {
      state.practices = { status: data.practiceStatus ?? state.practices.status, offset: Number(data.practiceOffset || 0), items: [] };
      await loadRoute("learning");
      return;
    }
    const signal = state.controller.signal;
    const done = message => {
      if (signal.aborted) return;
      setResult(message);
      void loadRoute("learning");
    };
    const ui = { signal, done, api, esc, fmtTime, invoke: invokeTool };
    if (data.practice) await openPractice(Number(data.practice), ui);
    else openCandidate(state.learning.candidates?.find(c => c.ID === Number(data.learningCandidate)), ui);
    return;
  }
  const schedulePage = event.target.closest("[data-schedule-offset]");
  if (schedulePage) {
    await visitSchedules({ ...state.schedulePage, offset: Number(schedulePage.dataset.scheduleOffset) });
    return;
  }
  const boardBtn = event.target.closest("[data-board-filter], [data-board-offset]");
  if (boardBtn) {
    const filter = boardBtn.dataset.boardFilter;
    await changeBoard(filter ? { filter } : { offset: Number(boardBtn.dataset.boardOffset) });
    return;
  }
  const row = event.target.closest("[data-select-kind]");
  if (row && (!event.target.closest("button") || row.matches("button")) && event.target.type !== "checkbox") {
    await selectRow(row);
    return;
  }
  const btn = event.target.closest("[data-action]");
  if (!btn) return;
  const action = btn.dataset.action;
  if (state.workflowPending && ["toggle-file", "toggle-material", "add-analysis-file", "remove-analysis-file", "clear-analysis"].includes(action)) {
    event.preventDefault();
    return;
  }
  if (action === "all-pages") {
    choosePage(state, { esc, icon }, openForm);
  } else if (action === "clear-display" && state.route === "chat") {
    const note = root.querySelector("[data-draft-status]");
    if (!ihtmlWorkspace || ihtmlWorkspace.chat.busy) {
      note.textContent = "请等当前回复完成。";
    } else {
      ihtmlWorkspace.chat.clear();
      root.querySelector("[data-created-pages]").replaceChildren();
      note.textContent = "";
    }
  } else if (action === "retry-pages") {
    void refreshPages(state, getIHTMLTicket, { esc, icon });
  } else if (action === "create-page" && state.route === "command") {
    document.querySelector("#assistant-start [data-mode=page]")?.click();
  } else if (action === "create-page" || action === "capture-page") {
    const container = state.assistantPanel || root;
    const host = container.querySelector("#ihtmlAssistant, #ihtmlWorkspace");
    const note = container.querySelector("[data-draft-status]");
    if (host && note) startPageDraft(host, ihtmlWorkspace?.chat, note);
  } else if (action === "forget-scope") {
    state.chatScope = null;
    btn.remove();
    ihtmlWorkspace?.chat.open();
  } else if (action === "focus-chat") {
    openAssistantPanel();
  } else if (action === "sidebar") {
    state.collapsed = !state.collapsed;
    document.querySelector(".app").classList.toggle("rail", state.collapsed);
    btn.setAttribute("aria-expanded", String(!state.collapsed));
  } else if (action === "show-search" || action === "close-search") {
    showSearch(action === "show-search");
  } else if (action === "toggle-logs") {
    state.logsOpen = !state.logsOpen;
    btn.closest("dialog")?.close();
    document.querySelector(".log-link").setAttribute("aria-expanded", String(state.logsOpen));
    document.querySelector(".app").classList.toggle("logs-folded", !state.logsOpen);
    document.querySelector("#logs").hidden = !state.logsOpen;
    if (state.logsOpen) {
      renderLogsOnly();
      await loadActionLogs();
    }
  } else if (action === "open-inbox") {
    openInbox({
      owner: state, api, ui: { esc, fmtTime, icon }, downloadFile,
      openTask: taskID => loadRoute("tasks", { taskID }),
    });
  } else if (action === "more-pages") {
    openForm("更多页面", morePages(state, navItems(), { esc, icon }), state.controller.signal);
  } else if (action === "close-inspector") {
    btn.closest("dialog")?.close();
  } else if (action === "board-retry") {
    await changeBoard({});
  } else if (action === "board-clear") {
    await changeBoard({ query: "", role: "all", filter: "all", scope: null });
  } else if (action === "board-history") {
    state.board.filter = "history";
    await loadRoute("tasks");
  } else if (action === "chat-history") {
    showHistory(api, state.controller.signal, { esc, fmtTime });
  } else if (action === "new-topic") {
    await newTopic(api, state.controller.signal, () => {
      ihtmlWorkspace?.chat.clear();
      state.chatScope = null;
      state.chatDraft = "";
      state.assistantDrafts.clear();
      void loadRoute("chat");
    });
  } else if (action === "draft-goal") {
    state.chatDraft = "我想实现的目标是「在这里填写目标」。请先帮我梳理交付物、负责人、前置条件和验收标准，有不清楚的地方先问我。";
    await loadRoute("chat");
  } else if (action === "followups" && state.route === "tasks") {
    showFollowups();
  } else if (action === "compose-task" && canUseTool("assign_task")) {
    startTask();
  } else if (action === "open-schedule") {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    await visitSchedules(scheduleFilter(Number(btn.dataset.id)));
  } else if (action === "reset-schedules") {
    await visitSchedules();
  } else if (["create-schedule", "edit-schedule", "subscribe-schedule", "cancel-schedule"].includes(action)) {
    const s = action === "create-schedule" ? null : selectedItem()?.item;
    if (action !== "create-schedule" && (!s || state.selected.kind !== "schedule")) return;
    editSchedule(action, s, {
      invoke: invokeTool, signal: state.controller.signal, esc, fmtTime, zone: state.scheduleZone,
      label: s && scheduleTitle(s), target: s && scheduleTarget(s),
      onSaved: (id, message) => visitSchedules(scheduleFilter(id), message),
    });
  } else if (action === "open-scope") {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    document.querySelector(".inspector-dialog")?.close();
    await loadRoute("tasks", { scope: taskScope(new URL(btn.href).searchParams, btn.dataset.name) });
  } else if (action === "open-task" || action === "refresh-task") {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const id = btn.dataset.id || state.selected?.id;
    document.querySelector(".inspector-dialog")?.close();
    await loadRoute("tasks", { taskID: id });
  } else if (action === "adjust-dispatch") {
    await adjustDispatch(btn);
  } else if (action === "more-activity") {
    await loadActivity(btn.closest(".task-activity"), api, { esc, fmtBytes, fmtTime, icon }, btn);
  } else if (action === "clear-delivery" || action === "clear-upload") {
    selectUploads(document.querySelector(action === "clear-upload" ? "#fileInput" : "#taskFiles"), true);
  } else if (action === "logout") {
    leaveSession();
  } else if (action === "invite-member" && canUseTool("invite_employee")) {
    inviteMember(invokeTool, state.controller.signal, fmtTime);
  } else if (action === "view-worker-binding") {
    const worker = state.workers.find(item => item.id === Number(btn.dataset.id));
    if (worker?.binding_expires_at) await showWorkerBinding(worker, api, state.controller.signal, fmtTime);
  } else if (action === "draft-worker") {
    state.chatDraft = btn.dataset.id ?
      `请为 AI 员工 #${btn.dataset.id} 补发一次性绑定码，告诉我旧绑定什么时候失效。` :
      "请创建一个 AI 员工，名字叫「资料助手」，并告诉我如何在工作机上绑定。";
    await loadRoute("chat");
  } else if (action === "refresh") {
    state.boardMessage = "";
    state.scheduleMessage = "";
    state.actionResult = "";
    state.relatedTask = null;
    await Promise.all([loadRoute(state.route), state.inbox.refresh()]);
  } else if (action === "clear-logs") {
    state.logs = [];
    state.actionTurns = [];
    state.logVersion++;
    renderLogsOnly();
  } else if (action === "clear-search") {
    await loadRoute(state.route);
  } else if (routeFromAction(action)) {
    await loadRoute(routeFromAction(action));
  } else if (action.startsWith("directory-")) {
    const direction = action.slice("directory-".length);
    const page = state.directory[state.route];
    await changeDirectory(direction === "reset" ? newDirectory() : moveDirectory(page, direction));
  } else if (action === "toggle-file" || action === "add-analysis-file") {
    const file = findFile(state, btn.dataset.id);
    if (file) changeSelection([file], action === "add-analysis-file" || btn.checked);
  } else if (action === "toggle-material") {
    const item = visibleMaterials(state).find(row => row.id === Number(btn.dataset.id));
    if (item && ownMaterial(item, state.me.id)) changeSelection(item.files, btn.checked);
  } else if (action === "remove-analysis-file" || action === "clear-analysis") {
    const selected = [...state.selectedFiles.values()].filter(f => !btn.dataset.id || f.id === Number(btn.dataset.id));
    changeSelection(selected, false);
  } else if (action === "material-page" || action === "material-scope") {
    await changeMaterialPage(btn);
  } else if (action === "batch-select-files") {
    const mine = visibleMaterials(state).filter(item => ownMaterial(item, state.me.id));
    changeSelection(mine.flatMap(item => item.files), true);
  } else if (action === "start-material-from-selection") {
    if (!canStartWorkflow() || !state.selectedFiles.size) return;
    state.selected = { kind: "file", id: selectedFileList()[0] };
    renderContent();
    renderInspector();
    revealInspector();
    document.querySelector("#materialInstruction")?.focus();
  } else if (action === "upload-files") {
    await uploadFiles();
  } else if (action === "download-file") {
    await downloadFile(btn.dataset.id, btn);
  } else if (action === "start-material") {
    await startMaterial();
  } else if (btn.closest(".task-actions") && btn.dataset.revision) {
    await runTaskAction(action, btn.dataset.id, btn.dataset.revision);
  } else if (action === "start-upgrade") {
    await startUpgrade();
  } else if (action === "test-model") {
    await checkSavedModel(state, api, updateModelDisplay);
  } else if (action === "apply-model") {
    await applyModel();
	} else if (action === "inspect-maintenance") {
		await runMaintenance("inspect");
	} else if (action === "apply-maintenance") {
		await runMaintenance("apply");
  }
});

onShellEvent("input", event => {
  const field = event.target.dataset?.taskField;
  if (field) {
    const panel = event.target.closest(".task-actions");
    const draft = taskDraft(state, panel.dataset.id, invokeTool);
    draft.values[field] = event.target.value;
    draft.revision = Number(panel.dataset.revision);
    return;
  }
  if (event.target.id !== "modelFilter" || !state.ai) return;
  const select = document.querySelector("#modelSelect");
  const options = modelOptions(state.ai, select.value, event.target.value);
  select.innerHTML = options.html;
  document.querySelector("#modelCount").textContent = options.count;
});

function showSearch(open) {
  const header = root.querySelector(".topbar");
  if (!header) return;
  header.classList.toggle("search-open", open);
  const input = header.querySelector("#globalSearch");
  if (open) input.select();
  else {
    input.blur();
    header.querySelector('[data-action="show-search"]').focus();
  }
}

document.addEventListener("click", event => {
  for (const menu of root.querySelectorAll(".topbar details[open]")) {
    if (!menu.contains(event.target) || event.target.closest("button")) menu.open = false;
  }
});

document.addEventListener("keydown", event => {
  if (event.isComposing || event.defaultPrevented || !state.me || document.querySelector("dialog[open]")) return;
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
    event.preventDefault();
    showSearch(true);
  } else if (event.key === "Escape") {
    const status = root.querySelector(".topbar details[open]");
    if (status) {
      status.open = false;
      status.querySelector("summary").focus();
    } else if (event.target.id === "globalSearch" || root.querySelector(".search-open")) {
      event.preventDefault();
      showSearch(false);
    }
  } else if (event.target.id === "globalSearch" && event.key === "Enter") {
    event.preventDefault();
    void performGlobalSearch(event.target.value);
  }
});

if (storage.token || tg) {
  enter(tg ? "" : storage.token).catch(err => {
    if (err.name === "AbortError") return;
    if (err.status === 401 && !tg) storage.token = "";
    renderLogin(err.message);
  });
} else {
  renderLogin();
}
