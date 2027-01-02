// Actions in a generated page or the SDK's chat belong to that instance.
// Do not interpret common names like data-action or form ids as host commands.
export function onShellEvent(type, handler, capture = false) {
  document.addEventListener(type, event => {
    if (!event.target.closest?.("#ihtmlWorkspace, #ihtmlAssistant")) return handler(event);
  }, capture);
}

// A device preference, independent of the signed-in identity. Keep it on
// <html> so a shell rebuild or a login in the same WebView retains the choice.
const preferences = {
  "data-solid": "nbco_reduce_transparency",
  "data-prism": "nbco_prism",
};

export function restoreAppearance(html) {
  try {
    for (const [attribute, key] of Object.entries(preferences)) {
      html.toggleAttribute(attribute, localStorage.getItem(key) === "1");
    }
  } catch { /* Private WebViews may disallow storage. */ }
}

export function setAppearance(html, attribute, enabled) {
  if (!Object.hasOwn(preferences, attribute)) return;
  html.toggleAttribute(attribute, enabled);
  try {
    if (enabled) localStorage.setItem(preferences[attribute], "1");
    else localStorage.removeItem(preferences[attribute]);
  } catch { /* The preference still applies in this document. */ }
}

// The task board and live task views must agree on submission and acceptance.
const states = {
  active: ["green", "活跃"],
  disabled: ["red", "已停用"],
  cancelled: ["amber", "已取消"],
  pending: ["amber", "待处理"],
  in_progress: ["blue", "进行中"],
  awaiting_input: ["amber", "待补充"],
  done: ["teal", "待验收"],
  accepted: ["green", "已完成"],
  split: ["blue", "已拆分"],
  queued: ["amber", "排队中"],
  claimed: ["blue", "执行中"],
  retry_wait: ["amber", "等待重试"],
  dispatch_paused: ["amber", "已暂停派发"],
  completed: ["green", "执行完成"],
};

export function statusAppearance(status) {
  return Object.hasOwn(states, status) ? states[status] : ["blue", status || "未知"];
}

const materialStates = {
  received: ["amber", "待指令"], queued: ["blue", "已排队"], processing: ["blue", "处理中"],
  needs_input: ["red", "需补充"], completed: ["green", "已完成"], ignored: ["", "已忽略"],
  observed: ["blue", "已观察"], active: ["amber", "需跟进"], resolved: ["green", "已闭合"],
  superseded: ["", "已替代"],
};

export function materialAppearance(status) {
  return Object.hasOwn(materialStates, status) ? materialStates[status] : ["", status || "未知"];
}

// Shared navigation and home views. Access comes from the caller's live capabilities.
export function pagesFor(admin, workflows, worker = false) {
  const pages = [
    ["command", "home", "首页", ""],
    ["tasks", "checkbox", "任务", ""],
    ["chat", "sparkles", "AI 助手", ""],
    ["workspace", "layout-dashboard", "我的页面", ""],
    ["files", "folder", "文件", "工作"],
    ...(worker ? [] : [["expenses", "receipt", "费用", ""]]),
    ["schedules", "calendar-time", "提醒", ""],
    ["people", "users", "团队成员", "团队"],
  ];
  if (admin || workflows) pages.push(["workers", "robot", "AI 员工", ""]);
  if (admin) pages.push(
    ["learning", "school", "学习与评测", "管理"],
    ["model", "brain", "模型管理", ""],
    ["ops", "shield-check", "系统运维", ""],
  );
  return pages;
}

export function avatar(name, esc) {
  const first = Array.from(String(name || "").trim())[0] || "·";
  return `<span class="avatar tone-${first.codePointAt(0) % 6}" aria-hidden="true">${esc(first.toUpperCase())}</span>`;
}

function account(me, { esc, icon }) {
  return `<div class="account">
    ${avatar(me.name, esc)}
    <div class="account-meta"><strong>${esc(me.name)}</strong><small>${me.is_superadmin ? "超级管理员" : "成员"}</small></div>
    <button class="icon-btn" data-action="logout" aria-label="退出登录" title="退出登录">${icon("logout")}</button>
  </div>`;
}

export function morePages(state, pages, ui) {
  const { icon } = ui;
  return `${account(state.me, ui)}
    <nav class="more-pages">
      ${pages.slice(4).map(([route, ico, label]) =>
        `<button type="button" class="btn" data-route="${route}">${icon(ico)}${label}</button>`).join("")}
      <button class="btn" data-action="refresh">${icon("refresh")}刷新</button>
      <button class="btn" data-action="toggle-logs" aria-expanded="${state.logsOpen}" aria-controls="logs">${icon("terminal-2")}运行日志</button>
    </nav>`;
}

export function renderShell(state, pages, { esc, icon, brand, mark, indicator, model, workers, telegram, unread, canCreate, solid, prism }) {
  const { route, search, logsOpen, collapsed } = state;
  const current = pages.find(page => route === page[0]);
  const home = route === "command" && !search;
  const chat = route === "chat" && !search;
  const link = ([key, ico, label]) => `<button title="${label}" aria-label="${label}" data-route="${key}"
      ${route === key ? 'aria-current="page"' : ""}>${icon(ico)}<span>${label}</span></button>`;
  const action = (name, ico, label, style = "") => `<button class="${style || "icon-btn"}" data-action="${name}" title="${label}" aria-label="${label}">
    ${icon(ico)}${style ? `<span>${label}</span>` : ""}</button>`;
  const logo = `<span class="brand-mark" aria-hidden="true">${esc(mark)}</span><span>${esc(brand)}</span>`;
  const primary = route === "workspace" && !search ? action("create-page", "plus", "新建页面", "btn primary") : chat
    ? `<details class="chat-options">
        <summary class="icon-btn" aria-label="对话选项" title="新话题、对话记录和清屏">${icon("dots")}</summary>
        <div class="system-popover">
          ${action("new-topic", "plus", "新话题", "menu-option")}
          ${action("chat-history", "history", "对话记录", "menu-option")}
          ${action("clear-display", "eye-off", "清屏并保留历史", "menu-option")}
        </div>
      </details>` + action("capture-page", "layout-dashboard", "生成页面", "btn primary")
    : home ? (canCreate ? action("compose-task", "plus", "创建任务", "btn") : "")
    : action("focus-chat", "sparkles", "问助手", "btn assistant-link");
  return `<div class="app route-${esc(route)}${search ? " searching" : ""}${logsOpen ? "" : " logs-folded"}${collapsed ? " rail" : ""}">
    <aside class="sidebar" aria-label="工作导航与账号">
      <button class="brand" data-route="command" title="${esc(brand)} 首页" aria-label="${esc(brand)} 首页">${logo}</button>
      <nav class="nav" id="main-nav" aria-label="主导航">
        ${pages.map(page => (page[3] ? `<div class="nav-group">${page[3]}</div>` : "") + link(page)).join("")}
      </nav>
      <button class="log-link" data-action="toggle-logs" aria-expanded="${logsOpen}" aria-controls="logs" title="运行日志" aria-label="运行日志">${icon("terminal-2")}<span>运行日志</span></button>
      ${account(state.me, { esc, icon })}
    </aside>
    <nav class="mobile-nav" aria-label="移动导航">
      ${pages.slice(0, 4).map(link).join("")}
      <button aria-label="更多页面" data-action="more-pages" ${pages.slice(4).includes(current) ? 'aria-current="page"' : ""}>${icon("dots")}<span>更多</span></button>
    </nav>
    <header class="topbar">
      <button class="icon-btn sidebar-switch" data-action="sidebar" aria-expanded="${!collapsed}" aria-controls="main-nav" aria-label="切换侧栏" title="切换侧栏">${icon("sidebar")}</button>
      ${home ? `<div class="mobile-title"><span class="brand">${logo}</span></div>` :
        `<h1 class="mobile-title">${search ? "搜索" : esc(current?.[2] || brand)}</h1>`}
      <div class="command-search">
        ${icon("search")}
        <input type="search" id="globalSearch" aria-label="搜索任务、成员、文件和项目" value="${esc(search?.query || "")}" placeholder="搜索任务、成员、文件…" enterkeyhint="search">
        <kbd>${/mac|ipad|iphone/i.test(navigator.platform) ? "⌘ K" : "Ctrl K"}</kbd>
        ${action("close-search", "x", "收起搜索")}
      </div>
      <span class="spacer"></span>
      ${action("show-search", "search", "搜索")}
      <div class="top-tools">
        <details class="system-info">
          <summary aria-label="运行状态与外观 · ${indicator.label}" title="运行状态与外观"><span data-model-status><span class="dot ${indicator.color}"></span>${indicator.label}</span>${icon("activity")}${icon("chevron-down")}</summary>
          <div class="system-popover">
            <strong>运行状态</strong><span class="mobile-status">${indicator.label}</span>
            <span>${icon("activity")}${telegram ? "Telegram" : "Web"}</span>
            <span data-worker-count title="实时在线或最近活跃 / 已启用的 AI 员工">${esc(workers)}</span>
            ${state.me.is_superadmin ? `<button data-route="model" title="模型管理 · ${esc(state.currentModel || "未设置")}">${icon("brain")}<span class="status-model-name">${esc(model)}</span>${icon("chevron-right")}</button>` : ""}
            <fieldset class="scenery">
              <legend>玻璃背景</legend>
              <label><input type="radio" name="scenery" value="lake" ${prism ? "" : "checked"}>湖光</label>
              <label><input type="radio" name="scenery" value="prism" ${prism ? "checked" : ""}>流光</label>
            </fieldset>
            <label class="appearance">降低透明度<input type="checkbox" role="switch" data-solid-toggle ${solid ? "checked" : ""}></label>
          </div>
        </details>
        ${action("refresh", "refresh", "刷新")}
        <button class="icon-btn inbox-button" data-action="open-inbox" title="站内通知" aria-label="站内通知">${icon("bell")}<b id="inbox-count" aria-live="polite">${unread}</b></button>
      </div>
      <div class="command-actions">${primary}</div>
    </header>
    <main class="main-shell">
      <section class="content" id="content"></section>
      <aside class="inspector" id="inspector" aria-label="当前详情"></aside>
    </main>
    <section class="log-panel">
      <div class="log-head">
        ${icon("terminal-2")}<strong>运行日志</strong>
        <span class="spacer"></span>
        ${action("clear-logs", "trash", "清空显示", "btn subtle")}
        ${action("toggle-logs", "x", "收起日志")}
      </div>
      <div class="log-table-wrap" id="logs" ${logsOpen ? "" : "hidden"}></div>
    </section>
  </div>`;
}

export function greeting(name, draft, { icon, esc }, now = new Date()) {
  const hour = now.getHours();
  const hello = hour < 5 ? "夜深了" : hour < 11 ? "早上好" : hour < 14 ? "中午好" : hour < 18 ? "下午好" : "晚上好";
  const date = now.toLocaleDateString("zh-CN", { month: "long", day: "numeric", weekday: "long" });
  return `<header class="welcome">
    <div class="welcome-copy">
      <span class="assistant-orb" aria-hidden="true"></span>
      <div>
        <h1>${hello}${name ? `，${esc(name)}` : ""}</h1>
        <span class="today">${esc(date)}</span>
      </div>
    </div>
    <form class="assistant-start" id="assistant-start">
      <textarea name="goal" rows="2" maxlength="8000" enterkeyhint="send" aria-label="告诉 AI 助手你的工作目标">${esc(draft || "")}</textarea>
      <div class="goal-controls">
        <div role="group" aria-label="助手模式">
          <button type="button" data-mode="chat">${icon("sparkles")}对话</button>
          <button type="button" data-mode="page">${icon("layout-dashboard")}生成页面</button>
        </div>
        <span class="spacer"></span><span class="goal-hint">Shift + Enter 换行</span>
        <button type="submit" aria-label="发送给 AI 助手" disabled>${icon("arrow-up")}</button>
      </div>
    </form>
    <div class="goal-prompts" role="group" aria-label="填写示例"></div>
  </header>`;
}

export function shortcuts(canInvite, icon) {
  const actions = [
    ["go-files", "folder-up", "上传文件"],
    ["create-schedule", "calendar-time", "新建提醒"],
    canInvite ? ["invite-member", "user-plus", "邀请成员"] : ["open-inbox", "bell", "站内通知"],
    ["chat-history", "history", "对话记录"],
  ];
  return `<section class="surface shortcuts"><h2>快捷操作</h2>
    <div>${actions.map(([action, ico, label]) =>
      `<button data-action="${action}">${icon(ico)}${label}</button>`).join("")}</div></section>`;
}

export function agenda(items, more, { icon, esc, fmtTime, scheduleTitle }) {
  const caption = items.length ? `<span class="count">${items.length}${more ? "+" : ""}</span>` : "";
  return `<section class="surface agenda" id="schedule-overview">
    <div class="aside-heading">
      <h2>近期提醒</h2>${caption}
      <button class="text-link" data-route="schedules">全部${icon("chevron-right")}</button>
    </div>
    ${items.length ? items.map(s =>
      `<button class="agenda-item" data-select-kind="schedule" data-id="${s.id}" aria-controls="inspector">
        <span>${esc(scheduleTitle(s))}</span><time title="本地时间">${esc(fmtTime(s.fire_at))}</time>
      </button>`).join("") : `<div class="agenda-empty">
        <p>暂无提醒</p>
        <button class="text-link" data-action="create-schedule">${icon("plus")}新建提醒</button>
      </div>`}
  </section>`;
}

// Use the existing headings for the stacked layout, including filtered rows.
export function labelTables(region) {
  for (const table of region.querySelectorAll(".data-table")) {
    const headings = table.tHead?.rows[0]?.cells;
    if (!headings || headings.length < 5) continue;
    const labels = Array.from(headings, heading => heading.textContent.trim());
    table.classList.add("responsive-table");
    for (const body of table.tBodies) {
      for (const row of body.rows) {
        for (const cell of row.cells) cell.dataset.label = labels[cell.cellIndex] || "";
      }
    }
  }
}
