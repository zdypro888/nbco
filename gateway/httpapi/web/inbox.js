import { openForm } from "./team.js";

export function unreadLabel(count) {
  return count > 99 ? "99+" : count > 0 ? String(count) : "";
}

// The header can be replaced by route transitions. Update just its counter,
// never the open form or chat. A slower poll can't undo a later read receipt.
export function watchInbox(owner, api) {
  const signal = owner.session.signal;
  let version = 0;
  const changes = new EventTarget();
  let active;
  let timer;
  function update(count) {
    if (signal.aborted || !Number.isSafeInteger(count) || count < 0) return;
    version++;
    const previous = owner.me.unread_notifications;
    owner.me.unread_notifications = count;
    const badge = document.querySelector("#inbox-count");
    if (badge) badge.textContent = unreadLabel(count);
    if (count !== previous) changes.dispatchEvent(new Event("change"));
    if (count > (previous ?? 0)) changes.dispatchEvent(new Event("arrival"));
  }
  function stop() {
    clearTimeout(timer);
    active?.controller.abort();
    active = null;
  }
  function schedule(delay) {
    clearTimeout(timer);
    if (!signal.aborted && !document.hidden) timer = setTimeout(() => void check(true), delay);
  }
  async function check(watch) {
    if (signal.aborted || document.hidden || (active && (watch || !active.watch))) return;
    stop();
    const current = version;
    const controller = new AbortController();
    active = { controller, watch };
    const known = owner.me.unread_notifications;
    const wait = watch && Number.isSafeInteger(known) && known >= 0;
    let delay = 10000;
    try {
      const query = wait ? `&known=${known}` : "";
      const result = await api("/api/inbox?count=1" + query, {
        quiet: true, signal: controller.signal, timeoutMs: wait ? 35000 : 10000,
      });
      if (!controller.signal.aborted && current === version) update(result.unread);
      // Older servers ignore 'known' and answer immediately. Fall back to
      // periodic counts rather than issuing a tight loop of requests.
      delay = wait && !result.watch ? 45000 : 350;
    } catch {
      // Keep the latest confirmed value through network changes.
    } finally {
      if (active?.controller === controller) {
        active = null;
        schedule(delay);
      }
    }
  }
  function resume() {
    stop();
    schedule(0);
  }
  document.addEventListener("visibilitychange", resume, { signal });
  globalThis.addEventListener?.("online", resume, { signal });
  signal.addEventListener("abort", stop, { once: true });
  schedule(350);
  return { update, refresh: () => check(false), changes };
}

export function messageHTML(message, { esc, fmtTime, icon }) {
  const { id, task_id: taskID, file_name: filename } = message;
  const delayed = Date.parse(message.created_at) - Date.parse(message.event_at) >= 120000;
  return `<article class="inbox-item ${message.read ? "" : "unread"}">
    <div class="inbox-meta">
      <time>${fmtTime(message.created_at)}</time>
      ${message.read ? "<span>已读</span>" : `<button class="btn subtle" data-read="${id}">标为已读</button>`}
    </div>
    ${delayed ? `<div class="inbox-origin">补发 · 事件发生于 ${fmtTime(message.event_at)}，请以最新状态为准。</div>` : ""}
    ${message.superseded ? `<strong class="inbox-origin">这次验收已处理或有变更，无需按此消息操作。</strong>` : ""}
    <p>${esc(message.text || (filename ? "收到文件" : "附件已不可用"))}</p>
    ${taskID ? `<button class="btn" data-notice="${id}" data-task="${taskID}">打开任务 #${taskID} ${icon("arrow-right")}</button>` : ""}
    ${filename ? `<button class="btn inbox-file" data-file="${id}" data-filename="${esc(filename)}">${icon("download")}${esc(filename)}</button>` : ""}
  </article>`;
}

export function openInbox({ owner, api, ui, openTask, downloadFile }) {
  const dialog = openForm("站内通知", "", owner.controller.signal);
  dialog.classList.add("inbox-dialog");
  const host = dialog.querySelector(".dialog-body");
  host.innerHTML = `<div class="inbox-list"></div><div role="alert" class="form-error"></div>`;
  const list = host.querySelector(".inbox-list");
  const alert = host.querySelector("[role=alert]");
  const history = [0];
  let page;
  let busy = false;
  function hint() {
    if (!dialog.open || !page) return;
    const current = owner.me.unread_notifications;
    const latest = list.querySelector("[data-latest]");
    const label = list.querySelector("[data-unread]");
    if (!latest || !label) return;
    label.textContent = `${current} 条未读`;
    latest.textContent = current > page.unread ? "有新通知，点击查看" :
      current < page.unread ? "已读状态有更新，刷新" : "刷新通知";
    latest.classList.toggle("primary", current !== page.unread);
    latest.classList.toggle("subtle", current === page.unread);
  }
  owner.inbox.changes.addEventListener("change", hint);
  dialog.addEventListener("close", () => owner.inbox.changes.removeEventListener("change", hint), { once: true });
  function render() {
    const entries = page.messages || [];
    list.innerHTML = `<div class="toolbar">
      <strong data-unread aria-live="polite">${page.unread} 条未读</strong>
      <button class="btn subtle" data-latest>刷新通知</button>
      ${entries.some(m => !m.read) ? '<button class="btn" data-page-read>本页全部已读</button>' : ""}
    </div>
    ${entries.map(m => messageHTML(m, ui)).join("") || '<div class="empty">还没有站内通知。未绑定 Telegram 的成员可以在这里查看派单和提醒。</div>'}
    <div class="toolbar">
      ${history.length > 1 ? '<button class="btn" data-previous>上一页</button>' : ""}
      ${page.next_before ? '<button class="btn" data-next>下一页</button>' : ""}
    </div>`;
  }
  async function read(ids) {
    if (!ids.length) return;
    const { unread } = await api("/api/inbox/read", { method: "POST", body: JSON.stringify({ ids }) });
    owner.inbox.update(unread);
    page.unread = unread;
    for (const m of page.messages) if (ids.includes(m.id)) m.read = true;
    if (dialog.open) render();
  }
  async function load(direction) {
    const next = direction === "next" ? page.next_before : direction === "previous" ? history.at(-2) : 0;
    if (!page) list.innerHTML = '<p role="status">正在读取通知…</p>';
    const result = await api("/api/inbox" + (next ? "?before=" + next : ""));
    if (!dialog.open) return;
    if (direction === "next") history.push(next);
    else if (direction === "previous") history.pop();
    else history.splice(1);
    page = result;
    owner.inbox.update(page.unread);
    render();
    dialog.scrollTop = 0;
  }
  async function run(action) {
    if (busy) return;
    busy = true;
    list.setAttribute("aria-busy", "true");
    alert.textContent = "";
    try {
      await action();
    } catch (err) {
      if (!dialog.open) return;
      if (!page) list.innerHTML = '<button class="btn" data-latest>重试</button>';
      alert.textContent = err.message;
      alert.scrollIntoView({ block: "nearest" });
    } finally {
      busy = false;
      list.setAttribute("aria-busy", "false");
    }
  }
  list.onclick = event => {
    const button = event.target.closest("button");
    if (!button) return;
    const data = button.dataset;
    void run(async () => {
      if ("read" in data) await read([Number(data.read)]);
      else if ("pageRead" in data) await read(page.messages.filter(m => !m.read).map(m => m.id));
      else if ("task" in data) {
        const id = Number(data.notice);
        if (page.messages.some(m => !m.read && m.id === id)) await read([id]);
        if (!dialog.open) return;
        dialog.close();
        await openTask(Number(data.task));
      } else if ("file" in data) await downloadFile(null, button, Number(data.file));
      else await load("next" in data ? "next" : "previous" in data ? "previous" : "latest");
    });
  };
  void run(() => load("latest"));
}
