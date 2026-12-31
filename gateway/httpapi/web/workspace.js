import { requestJSON } from "./http-client.js";

// The CSSOM has already parsed shorthand, hex and rgb() declarations. Only
// substitute opaque neutral UI colors, retaining the original for print,
// paper previews and editors. Never rewrite the saved Item or its scripts.
function neutralLevel(value) {
  if (value === "white") return 255;
  const match = /^rgb\((\d+),\s*(\d+),\s*(\d+)\)$/.exec(value);
  if (!match) return null;
  const rgb = match.slice(1).map(Number);
  const low = Math.min(...rgb);
  // Near white, even a small channel difference can be a status tint.
  const tolerance = low >= 200 ? 12 : 32;
  return Math.max(...rgb) - low <= tolerance ? low : null;
}

function themeRules(rules) {
  for (const rule of rules) {
    if (rule.cssRules) themeRules(rule.cssRules);
    const style = rule.style;
    if (!rule.selectorText || !style) continue;
    const paint = style.backgroundColor;
    const fill = neutralLevel(paint);
    const nearWhite = fill >= 240;
    // An authored color or image owns its descendants' contrast too. The
    // text and its backdrop often live in different rules (e.g. chart keys).
    // Blink returns "initial" and WebKit "none" for an omitted image.
    const image = !["", "initial", "none"].includes(style.backgroundImage);
    const painted = paint && !["transparent", "initial", "inherit", "unset"].includes(paint);
    if (image || (painted && !nearWhite) || ["fixed", "absolute"].includes(style.position)) {
      for (const token of ["fill", "field", "tint", "sticky", "muted", "rule"]) {
        style.setProperty(`--nbco-${token}`, "initial");
      }
      continue;
    }
    const replace = (name, token) => {
      const original = style.getPropertyValue(name);
      style.setProperty(name, `var(--nbco-${token}, ${original})`, style.getPropertyPriority(name));
    };
    // Sticky headers must still mask the rows passing under them.
    if (nearWhite) {
      const surface = fill >= 252 ? "fill" : "tint";
      replace("background-color", style.position === "sticky" ? "sticky" : surface);
    }
    const ink = neutralLevel(style.color);
    if (ink >= 75 && ink <= 155) replace("color", "muted");
    if (neutralLevel(style.borderColor) >= 210) replace("border-color", "rule");
    else if (neutralLevel(style.borderBottomColor) >= 210) replace("border-bottom-color", "rule");
  }
}

export function bindWorkspaceTheme(host) {
  const root = host.querySelector(":scope > .ihtml-root");
  const app = root?.querySelector(":scope > .ihtml-app");
  if (!app) return;

  // Layout can reparent a section after item-applied, creating a new sheet.
  // Observe only the two insertion points, never each row or script update.
  const seen = new WeakSet();
  if (!app.hasAttribute("tabindex")) app.tabIndex = 0;
  function update() {
    for (const node of root.querySelectorAll(":scope > style[data-ihtml-id], :scope > .ihtml-app > section[data-ihtml-id] style")) {
      const sheet = node.sheet;
      if (!sheet || seen.has(sheet)) continue;
      themeRules(sheet.cssRules);
      seen.add(sheet);
    }
    // A saved report may have a second scroll area with no controls.
    for (const table of app.querySelectorAll(":scope > section[data-ihtml-id] table")) {
      const box = table.parentElement;
      if (box.hasAttribute("tabindex")) continue;
      if (/auto|scroll/.test(getComputedStyle(box).overflow)) box.tabIndex = 0;
    }
  }
  const observer = new MutationObserver(update);
  observer.observe(root, { childList: true });
  observer.observe(app, { childList: true });
  update();
  return () => observer.disconnect();
}

export function normalizeWorkspacePage(value) {
  const page = typeof value === "string" ? value.trim() : "";
  return /^[a-z0-9][a-z0-9_-]{0,63}$/.test(page) ? page : "";
}

// Only the scoped registry is authoritative. Keep the last few names (never
// titles, content, or tickets) for ordering within the current browser tab.
export function pageList(pages) {
  const entries = pages.filter(p => p?.name && normalizeWorkspacePage(p.name) === p.name)
    .map(({ name, title }) => ({ name, title: String(title || name) }));
  // The registry identifies pages by name, but the menu shows human titles.
  // Distinguish homonyms in registry order, before sorting by recency.
  const totals = new Map(), counts = new Map();
  for (const { title } of entries) totals.set(title, (totals.get(title) || 0) + 1);
  for (const entry of entries) {
    const { title } = entry;
    if (totals.get(title) > 1) {
      counts.set(title, (counts.get(title) || 0) + 1);
      entry.title += " · " + counts.get(title);
    }
  }
  return entries;
}

function recent(id) {
  try {
    const saved = JSON.parse(sessionStorage.getItem("nbco-pages:" + id));
    if (Array.isArray(saved)) return saved.slice(0, 4);
  } catch { /* storage may be disabled */ }
  return [];
}

export function rememberPage(id, page) {
  if (!page || normalizeWorkspacePage(page) !== page) return;
  try {
    sessionStorage.setItem("nbco-pages:" + id, JSON.stringify([page, ...recent(id).filter(p => p !== page)].slice(0, 4)));
  } catch { /* the registry remains usable */ }
}

export function orderedPages(pages, names) {
  const rank = name => names.includes(name) ? names.indexOf(name) : names.length;
  return pages.slice().sort((a, b) => rank(a.name) - rank(b.name));
}

export function pageLink(page, { icon, esc }) {
  return `<a href="?view=workspace&amp;workspace_page=${encodeURIComponent(page.name)}" data-open-page="${esc(page.name)}"
    title="${esc(page.title)} · ${esc(page.name)}">${icon("layout-dashboard")}<span>${esc(page.title)}</span>${icon("chevron-right")}</a>`;
}

export function shelf(state, ui, failed = false) {
  const { icon } = ui;
  const pages = state.workspacePages;
  const create = `<button type="button" class="text-link" data-action="create-page">${icon("plus")}新建页面</button>`;
  return `<div class="aside-heading"><h2>我的页面</h2>
    <button class="text-link" ${pages?.length && !failed ? 'data-action="all-pages"' : 'data-route="workspace"'}>全部${icon("chevron-right")}</button>
  </div>${failed ? '<button class="text-link" data-action="retry-pages">读取失败，点击重试</button>' :
    !pages ? '<p role="status">正在读取页面…</p>' :
    pages.length ? orderedPages(pages, recent(state.me.id)).slice(0, 4).map(page => pageLink(page, ui)).join("") :
      "<p>把常看的进度、清单或报表交给 AI，生成后可以在这里再次打开。</p>"}${create}`;
}

export function choosePage(state, ui, openForm) {
  const dialog = openForm("我的页面", `<div class="page-directory">
    <input class="input" type="search" aria-label="搜索我的页面" placeholder="按标题或页面名搜索" autofocus>
    <div class="page-shelf" aria-live="polite"></div>
  </div>`, state.controller.signal);
  const input = dialog.querySelector("input");
  const list = dialog.querySelector(".page-shelf");
  const pages = orderedPages(state.workspacePages || [], recent(state.me.id));
  input.oninput = () => {
    const query = input.value.trim().toLowerCase();
    list.innerHTML = pages.filter(p => (p.title + " " + p.name).toLowerCase().includes(query))
      .map(p => pageLink(p, ui)).join("") || "<p>没有匹配的页面</p>";
  };
  input.oninput();
}

// Runs apart from the main dashboard and chat mount. A slow or unavailable
// registry must never suppress a user's question or replace their draft.
export async function refreshPages(owner, ticket, ui, beforeTurn, savedPages) {
  const { signal } = owner.controller;
  const seq = owner.pageRead = (owner.pageRead || 0) + 1;
  const panel = owner.assistantPanel;
  const current = () => !signal.aborted && seq === owner.pageRead && panel === owner.assistantPanel && (!owner.search || panel);
  const notice = beforeTurn !== undefined && (panel || document).querySelector("[data-created-pages]");
  if (notice) notice.innerHTML = "";
  const list = document.querySelector(".home .page-shelf");
  try {
    const token = await ticket();
    if (!current()) return;
    const { data } = await requestJSON("/ui/api/pages", {
      headers: { "X-Ihtml-User": token }, signal, timeoutMs: 6000,
    });
    if (!current()) return;
    const pages = pageList(data.pages);
    owner.workspacePages = pages;
    if (list?.isConnected) list.innerHTML = shelf(owner, ui);
    if (notice) {
      // Ignore unrelated changes from another tab when the publisher
      // returned a receipt. Resolve names only against the fresh registry.
      const known = new Set(beforeTurn?.map(p => p.name));
      const links = pages.filter(p => savedPages ? savedPages.has(p.name) : beforeTurn && !known.has(p.name));
      if (!links.length) return;
      const label = !beforeTurn ? "已保存页面" : links.every(p => !known.has(p.name)) ? "新页面" :
        links.every(p => known.has(p.name)) ? "已更新" : "已保存页面";
      notice.innerHTML = `<span>${label}</span>${links.map(page => pageLink(page, ui)).join("")}`;
    }
  } catch {
    if (current() && list?.isConnected) list.innerHTML = shelf(owner, ui, true);
  }
}

// Explicitly choosing the mode authorizes the request. Suggested prompts only
// fill the composer and never trigger a turn on their own.
const modes = {
  chat: {
    placeholder: "描述你的工作目标，或直接问我…",
    prompts: [
      ["list", "梳理待办", "帮我按紧急程度整理今天的待办，标出需要我亲自决定的事项。"],
      ["clipboard-list", "总结本周", "根据我有权查看的工作记录，总结本周进展、阻塞和下一步，并标明依据。"],
      ["route", "拆解目标", "请把下面的目标拆成交付物、步骤和验收标准，信息不够时先问我。\n"],
    ],
  },
  page: {
    placeholder: "想要什么页面？描述内容、筛选方式和你最关心的信息…",
    prompts: [
      ["checkbox", "交付跟踪", "展示我负责的任务、截止时间和状态，支持搜索和刷新。"],
      ["users", "团队周报", "按成员汇总本周的完成情况和仍在等待的工作，标注统计范围。"],
      ["folder", "资料清单", "按最近更新时间整理我能查看的文件，列出文件名、类型和时间。"],
    ],
  },
};

export function goalRequest(mode, value) {
  const text = value.trim();
  if (!text) return "";
  return mode === "page" ? "请在我的工作台新建一个可复用的页面，保留原有页面。需求如下。\n" + text : text;
}

export function bindComposer(header, state, icon) {
  const form = header.querySelector("#assistant-start");
  const input = form.elements.goal;
  const send = form.querySelector("[type=submit]");
  const suggestions = header.querySelector(".goal-prompts");
  const resize = () => {
    input.style.height = "auto";
    input.style.height = input.scrollHeight + "px";
    send.disabled = !input.value.trim();
  };
  const fill = value => {
    if (value.length > input.maxLength) { input.focus(); return; }
    input.value = state.homeDraft = value;
    resize();
    input.focus({ preventScroll: true });
    form.scrollIntoView({ block: "nearest" });
  };
  const choose = mode => {
    state.homeMode = mode;
    const config = modes[mode];
    input.placeholder = config.placeholder;
    input.setAttribute("aria-label", mode === "page" ? "描述要生成的页面" : "告诉 AI 助手你的工作目标");
    send.title = mode === "page" ? "发送页面需求" : "发送给 AI 助手";
    send.setAttribute("aria-label", send.title);
    for (const button of form.querySelectorAll("[data-mode]")) button.setAttribute("aria-pressed", String(button.dataset.mode === mode));
    suggestions.innerHTML = config.prompts.map(([ico, label], i) =>
      `<button type="button" data-prompt="${i}">${icon(ico)}${label}</button>`).join("");
  };
  input.oninput = () => { state.homeDraft = input.value; resize(); };
  input.onkeydown = event => {
    if (event.key !== "Enter" || event.shiftKey || event.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    if (!send.disabled) form.requestSubmit();
  };
  header.onclick = event => {
    const button = event.target.closest("[data-mode],[data-prompt]");
    if (!button) return;
    if (button.dataset.mode) {
      choose(button.dataset.mode);
      fill(input.value);
    } else {
      const sample = modes[state.homeMode].prompts[Number(button.dataset.prompt)][2];
      // Preserve user text, including when selecting a sample after typing.
      fill(input.value.trim() ? input.value.trimEnd() + "\n" + sample : sample);
    }
  };
  choose(state.homeMode);
  resize();
}

// Include only a visible, stable reference. The backend treats browser
// context as untrusted display information and rechecks tool permissions.
export function assistantScope(owner, pages, detailVisible) {
  if (owner.search) return null;
  const page = pages.find(([route]) => route === owner.route);
  if (!page) return null;
  const [, , label] = page;
  let title = label;
  const id = Number(owner.selected?.id);
  const kind = { task: "任务", file: "文件", schedule: "提醒", worker: "AI 员工" }[owner.selected?.kind];
  if (detailVisible && kind && Number.isSafeInteger(id) && id > 0) title = `${kind} #${id}`;
  if (owner.route === "expenses" && /^\d{4}-\d{2}$/.test(owner.expenses?.month)) {
    title = `${owner.expenses.month} · ${owner.expenses.team ? "团队" : "我的"}费用`;
  }
  return { path: "/" + owner.route, title };
}

export function startPageDraft(host, chat, note) {
  note.textContent = "";
  if (!chat || chat.busy) {
    note.textContent = chat ? "请等当前回复完成。" : "助手正在连接，请稍后再试。";
    return;
  }
  chat.open();
  const input = host.querySelector(".ihtml-chat-foot textarea");
  if (!input) {
    note.textContent = "助手暂时不可用，请刷新重试。";
    return;
  }
  if (input.value) {
    note.textContent = "已保留未发送的草稿。";
    return;
  }
  const reuse = host.id === "ihtmlAssistant" && chat.getMessages().some(m => m.role === "user");
  const draft = reuse ? "请把刚才的结果整理成一个可复用的新页面，保留原有页面。" : "请在我的工作台新建一个页面，";
  if (chat.draft(draft)) input.setSelectionRange(draft.length, draft.length);
}
