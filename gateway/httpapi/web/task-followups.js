import { openForm, formBusy } from "./team.js";

const path = "/api/task-followups";
const pageSize = 8;

function updateCount(owner, page) {
  owner.followups = page.enabled ? page.pending : null;
  const button = document.querySelector('[data-action="followups"]');
  if (!button) return;
  button.hidden = !page.enabled;
  const count = button.querySelector("span");
  count.textContent = String(page.pending);
  count.hidden = !page.pending;
}

// No extra polling or group content in the board. A more recent dialog
// response always takes precedence over an outstanding count request.
export function watchFollowups(owner, api, initial) {
  const signal = owner.controller.signal;
  let generation = 0;
  owner.followupPage = page => {
    generation++;
    if (!signal.aborted) updateCount(owner, page);
  };
  async function refresh() {
    if (signal.aborted || document.hidden) return;
    const current = ++generation;
    try {
      const page = await api(path + "?limit=0", { quiet: true, signal });
      if (!signal.aborted && current === generation) updateCount(owner, page);
    } catch { /* A transient error must not block the task board. */ }
  }
  if (initial) void refresh();
  owner.inbox.changes.addEventListener("arrival", refresh, { signal });
  document.addEventListener("visibilitychange", refresh, { signal });
}

export function followupRow(item, { esc, fmtTime, statusPill, canCreate }) {
  const source = /^https:\/\/t\.me\/c\/\d+\/\d+$/.test(item.source_url)
    ? `<a href="${esc(item.source_url)}" target="_blank" rel="noopener noreferrer">查看原消息</a>` : "";
  const risk = item.kind === "risk";
  const title = item.title || item.content;
  const summary = item.title && item.content !== item.title ? esc(item.content) : "";
  let result = "";
  let actions = `${canCreate ? '<button class="btn" data-create>转为任务</button>' : ""}
    <button class="btn" data-choose>关联任务</button>
    <button class="btn" data-handled>已跟进</button>
    <button class="btn subtle" data-ignore>忽略</button>`;
  if (item.review_id) {
    if (item.task_id) {
      result = `<button class="followup-task" data-open>${statusPill(item.task_status)}
        <span>#${esc(item.task_id)} ${esc(item.task_title)}</span></button>
        <span>${esc(item.assignee)}${item.deadline ? " · " + esc(fmtTime(item.deadline)) + " 截止" : ""}</span>`;
    } else if (item.outcome === "link") result = "关联任务已不可见";
    else result = `${item.outcome === "handled" ? '<span class="pill green">已跟进</span>' : "已忽略"}
      <time>${esc(fmtTime(item.reviewed_at))}</time>`;
    actions = `<button class="btn subtle" data-restore>${item.outcome === "link" ? "解除关联" : "恢复"}</button>`;
  }
  return `<article data-item="${esc(item.id)}">
    <div class="followup-meta"><span class="pill ${risk ? "amber" : "blue"}">${risk ? "风险" : "约定"}</span>
      <span>${esc(item.group)}</span><time>${esc(fmtTime(item.event_at))}</time>${source}</div>
    <h3>${esc(title)}</h3>
    ${summary ? `<p>${summary}</p>` : ""}
    ${item.suggested_id ? `<button class="followup-hint" data-hint>群里提到 #${esc(item.suggested_id)} · ${esc(item.suggested_title)} ›</button>` : ""}
    <div class="followup-actions">${result}${actions}</div>
  </article>`;
}

function pager(total, offset, size) {
  if (total <= size) return "";
  return `<div class="followup-pager">
    <button class="btn" data-page="${offset-size}" ${!offset ? "disabled" : ""}>上一页</button>
    <span>${offset+1}–${Math.min(offset+size, total)} / ${total}</span>
    <button class="btn" data-page="${offset+size}" ${offset+size >= total ? "disabled" : ""}>下一页</button>
  </div>`;
}

export function openFollowups({ owner, api, ui, startTask, openTask, focus }) {
  const { esc, statusPill } = ui;
  const signal = owner.controller.signal;
  const dialog = openForm("群聊跟进", '<div role="status">正在读取…</div>', signal);
  dialog.classList.add("followup-dialog");
  const body = dialog.querySelector(".dialog-body");
  let view = "pending", offset = 0, items = [], choosing, search = "", request;
  dialog.addEventListener("close", () => request?.abort(), { once: true });
  const live = () => dialog.open && !signal.aborted;

  async function read(url, display) {
    request?.abort();
    const ctrl = request = new AbortController();
    body.setAttribute("aria-busy", "true");
    try {
      const page = await api(url, { signal: ctrl.signal, quiet: true });
      if (live() && !ctrl.signal.aborted) return display(page);
    } catch (err) {
      if (!live() || ctrl.signal.aborted) return;
      body.innerHTML = `<p role="alert">${esc(err.message)}</p><button class="btn" data-reload>重新加载</button>`;
    } finally {
      if (request === ctrl) body.removeAttribute("aria-busy");
    }
  }

  function list(notice = "", keepScroll = false) {
    choosing = null;
    return read(`${path}?view=${view}&limit=${pageSize}&offset=${offset}` + (focus ? '&focus='+encodeURIComponent(focus) : ''), page => {
      owner.followupPage(page);
      const pending = view === "pending";
      const total = pending ? page.pending : page.handled;
      if (offset && !page.items.length) {
        offset = Math.max(0, Math.ceil(total / pageSize) - 1) * pageSize;
        return list(notice);
      }
      items = page.items;
      if (focus && !offset && pending && items[0]?.id !== focus && !notice) notice = '这条待办已处理或已不可见。';
      focus = pending && items[0]?.id !== focus && !offset ? 0 : focus;
      const empty = !page.enabled ? "你还没有负责的群事件监控。" :
        pending ? "暂无待跟进的约定或风险。" : "已关联和已忽略的事项会显示在这里。";
      body.innerHTML = `<fieldset>
        <div class="board-filters">
          <button data-view="pending" aria-pressed="${pending}">待处理 <b>${page.pending}</b></button>
          <button data-view="handled" aria-pressed="${!pending}">已处理 <b>${page.handled}</b></button>
          <button data-reload>刷新</button>
        </div>
        <div role="status">${esc(notice || (pending ? "AI 根据群消息整理，请核对后再派发。" : "解除关联会恢复待处理，原任务保持不变。"))}</div>
        <div class="followup-items">${items.map(item => followupRow(item, ui)).join("") || `<div class="empty">${empty}</div>`}</div>
        ${pager(total, offset, pageSize)}
      </fieldset>`;
      if (!keepScroll) dialog.scrollTop = 0;
    });
  }

  function choose(item, query = "", start = 0) {
    choosing = item;
    search = query;
    const params = new URLSearchParams({ q: query, limit: 6, offset: start });
    if (item.project_id) params.set("project_id", item.project_id);
    body.innerHTML = `<fieldset>
      <button class="btn subtle" data-back>← 返回跟进清单</button>
      <h3>${esc(item.title || item.content)}</h3>
      <p>只在你的清单里关联，原任务和群消息都不会改变。</p>
      <form role="search">
        <input class="input" name="q" type="search" aria-label="搜索在办任务" maxlength="120" value="${esc(query)}" placeholder="输入任务名称、#编号或负责人">
        <button class="btn">搜索</button>
      </form>
      <div data-options role="status">正在查找在办任务…</div>
    </fieldset>`;
    dialog.scrollTop = 0;
    body.querySelector("form").onsubmit = event => {
      event.preventDefault();
      choose(item, event.currentTarget.elements.q.value.trim());
    };
    void read("/api/task-board?" + params, page => {
      body.querySelector("[data-options]").innerHTML = page.tasks.map(task => `
        <div class="followup-option"><div><strong>${esc(task.title)}</strong>
          <small>#${esc(task.id)} · ${esc(task.assignee_name)} ${statusPill(task.status)}</small></div>
          <button class="btn" data-link="${esc(task.id)}">关联</button>
        </div>`).join("") + pager(page.counts.all, start, 6) || '<p class="empty">没有匹配的在办任务。</p>';
    });
  }

  async function review(item, payload, notice) {
    formBusy(dialog, true);
    try {
      await api(path + "/" + item.id, { method: "POST", body: JSON.stringify(payload) });
      focus = 0;
      if (live()) await list(notice, payload.action !== "link");
    } catch (err) {
      if (live()) await list(err.message);
    } finally {
      if (live()) formBusy(dialog, false);
    }
  }

  body.addEventListener("click", event => {
    const button = event.target.closest("button");
    if (!button || !live() || dialog.getAttribute("aria-busy") === "true") return;
    const data = button.dataset;
    if (data.view) { view = data.view; offset = 0; return list(); }
    if ("reload" in data || "back" in data) return list();
    if (body.getAttribute("aria-busy") === "true") return;
    if (data.page) {
      if (choosing) return choose(choosing, search, Number(data.page));
      offset = Number(data.page);
      return list();
    }
    if (data.link && choosing) return review(choosing, { action: "link", task_id: Number(data.link) }, "已关联任务，可在「已处理」查看进度。");
    const item = items.find(row => row.id === Number(button.closest("[data-item]")?.dataset.item));
    if (!item) return;
    if ("choose" in data || "hint" in data) return choose(item, item.suggested_id ? "#" + item.suggested_id : "");
    if ("handled" in data) return review(item, { action: "handled" }, "已记录跟进时间，可在「已处理」恢复。");
    if ("ignore" in data) return review(item, { action: "ignore" }, "已忽略，可在「已处理」恢复。");
    if ("restore" in data) return review(item, { action: "restore", review_id: item.review_id }, "已恢复到待处理。");
    if ("open" in data) { dialog.close(); openTask(item.task_id); }
    if ("create" in data && ui.canCreate) {
      dialog.addEventListener("close", () => { if (!signal.aborted) startTask(item); }, { once: true });
      dialog.close();
    }
  });
  list();
}
