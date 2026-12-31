import { openForm, formBusy, formTool } from "./team.js";

const path = "/api/task-followups";
const pageSize = 8;
const batchSize = 50;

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

function followupMeta(item, { esc, fmtTime }) {
  const source = /^https:\/\/t\.me\/c\/\d+\/\d+$/.test(item.source_url)
    ? `<a href="${esc(item.source_url)}" target="_blank" rel="noopener noreferrer">查看原消息</a>` : "";
  const risk = item.kind === "risk";
  const label = item.hint ? "线索" : risk ? "风险" : "约定";
  return `<div class="followup-meta"><span class="pill ${risk && !item.hint ? "amber" : "blue"}">${label}</span>
      <span>${esc(item.group)}</span><time>${esc(fmtTime(item.event_at))}</time>${source}</div>`;
}

export function followupRow(item, ui) {
  const { esc, fmtTime, statusPill, canCreate } = ui;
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
    ${followupMeta(item, ui)}
    <h3>${esc(title)}</h3>
    ${summary ? `<p>${summary}</p>` : ""}
    ${item.suggested_id ? `<button class="followup-hint" data-hint>群里提到 #${esc(item.suggested_id)} · ${esc(item.suggested_title)} ›</button>` : ""}
    <div class="followup-actions">${result}${actions}</div>
  </article>`;
}

// A suggestion can only rearrange rows from this page. Use local text and
// ordering, and never treat model output as an operation or a selection.
export function followupGroups(items, data) {
  const stale = () => { throw Object.assign(new Error("记录已变化，已重新读取，请再次核对。"), { type: "followup_changed" }); };
  if (data?.count !== items.length || !Array.isArray(data.groups)) stale();
  const remaining = new Map(items.map(item => [item.id, item]));
  const groups = data.groups.map(refs => {
    if (!Array.isArray(refs) || refs.length < 2) stale();
    const ids = new Set();
    for (const ref of refs) {
      const row = remaining.get(ref?.id);
      if (!row?.version || row.version !== ref.version) stale();
      ids.add(row.id);
      remaining.delete(row.id);
    }
    return items.filter(row => ids.has(row.id));
  });
  return { groups, others: Array.from(remaining.values()) };
}

export function selectionRows({ groups, others, selected }, ui) {
  const { esc } = ui;
  function row(item, latest = false) {
    const details = item.title && item.content && item.content !== item.title;
    return `<div class="followup-pick">
      <label><input type="checkbox" data-pick="${esc(item.id)}" ${selected.has(item.id) ? "checked" : ""}>
        <span>${latest ? '<b>最新</b> ' : ""}${esc(item.title || item.content)}</span></label>
      ${followupMeta(item, ui)}
      ${details ? `<details><summary>查看摘要</summary><p>${esc(item.content)}</p></details>` : ""}
    </div>`;
  }
  return groups.map((group, index) => `<section class="followup-group">
    <div class="followup-controls">
      <strong>可能是同一件事 · ${group.length} 条</strong>
      <button class="text-link" data-earlier="${index}">本组只选较早的 ${group.length-1} 条</button>
    </div>
    ${group.map((item, i) => row(item, i === 0)).join("")}
  </section>`).join("") + (groups.length && others.length ? "<h3>其余记录</h3>" : "") +
    others.map(item => row(item)).join("");
}

function pager(total, offset, size) {
  if (total <= size) return "";
  return `<div class="followup-pager">
    <button class="btn" data-page="${offset-size}" ${!offset ? "disabled" : ""}>上一页</button>
    <span>${offset+1}–${Math.min(offset+size, total)} / ${total}</span>
    <button class="btn" data-page="${offset+size}" ${offset+size >= total ? "disabled" : ""}>下一页</button>
  </div>`;
}

export function openFollowups({ owner, api, ui, startTask, openTask, focus, invoke }) {
  const { esc, statusPill } = ui;
  const signal = owner.controller.signal;
  const dialog = openForm("群聊跟进", '<div role="status">正在读取…</div>', signal);
  dialog.classList.add("followup-dialog");
  const body = dialog.querySelector(".dialog-body");
  let view = "pending", offset = 0, items = [], choosing, search = "", request;
  let batch, options = [];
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
    const size = batch ? batchSize : pageSize;
    return read(`${path}?view=${view}&limit=${size}&offset=${offset}` + (focus ? '&focus='+encodeURIComponent(focus) : ''), page => {
      owner.followupPage(page);
      const pending = view === "pending";
      const total = pending ? page.pending : page.handled;
      if (offset && !page.items.length) {
        offset = Math.max(0, Math.ceil(total / size) - 1) * size;
        return list(notice);
      }
      items = page.items;
      if (batch && pending && items.length) {
        batch = { total, notice, selected: new Set(), groups: [], others: items };
        return showBatch();
      }
      batch = null;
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
        <div class="followup-controls">
          <div role="status">${esc(notice || (pending ? (page.hints ?
            `含 ${page.hints} 条线索，未计入今日待办。` : "根据群消息整理，请核对后再派发。") :
            "恢复或解除关联只影响本人的清单。"))}</div>
          ${pending && total > 1 ? '<button class="btn" data-batch>批量整理</button>' : ""}
        </div>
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
      <button class="btn subtle" data-back>← ${batch ? "返回选择" : "返回跟进清单"}</button>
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
      options = page.tasks;
      body.querySelector("[data-options]").innerHTML = options.map(task => `
        <div class="followup-option"><div><strong>${esc(task.title)}</strong>
          <small>#${esc(task.id)} · ${esc(task.assignee_name)} ${statusPill(task.status)}</small></div>
          <button class="btn" data-link="${esc(task.id)}">关联</button>
        </div>`).join("") + pager(page.counts.all, start, 6) || '<p class="empty">没有匹配的在办任务。</p>';
    });
  }

  async function review(id, payload, notice) {
    if (!live() || dialog.getAttribute("aria-busy") === "true") return;
    formBusy(dialog, true);
    try {
      await api(path + "/" + id, { method: "POST", body: JSON.stringify(payload) });
      focus = 0;
      if (batch) { batch = null; offset = 0; }
      if (live()) await list(notice, id !== "batch" && payload.action !== "link");
    } catch (err) {
      if (live()) await list(err.message);
    } finally {
      if (live()) formBusy(dialog, false);
    }
  }

  function picked() {
    return items.filter(item => batch.selected.has(item.id));
  }

  function updateSelection() {
    const rows = picked();
    const projects = new Set(rows.map(row => row.project_id).filter(Boolean));
    body.querySelector("[data-picked]").textContent = `已选 ${rows.length} 条`;
    for (const button of body.querySelectorAll("[data-review]")) {
      button.disabled = !rows.length || (button.dataset.review === "link" && projects.size > 1);
    }
    body.querySelector("[data-mixed]").hidden = projects.size <= 1;
  }

  function showBatch() {
    choosing = null;
    request?.abort();
    body.removeAttribute("aria-busy");
    const canCompare = invoke && items.length > 1;
    body.innerHTML = `<fieldset>
      <div class="followup-controls">
        <button class="btn subtle" data-exit>← 返回清单</button>
        ${canCompare ? '<button class="btn" data-compare>AI 找相似</button>' : ""}
      </div>
      <div role="status">${esc(batch.notice || (canCompare ?
        "可直接勾选。AI 仅比较本页标题、日期和匿名分组信息，结果由你核对。" : "勾选需要一起处理的记录。"))}</div>
      ${batch.total > batchSize ? '<small>每次最多整理本页 50 条。翻页会清空选择。</small>' : ""}
      <div class="followup-choices">${selectionRows(batch, ui)}</div>
      ${pager(batch.total, offset, batchSize)}
      <div class="followup-bar">
        <div class="followup-controls">
          <span data-picked aria-live="polite"></span>
          <button class="btn" data-review="link">关联任务</button>
          <button class="btn" data-review="handled">已跟进</button>
          <button class="btn subtle" data-review="ignore">忽略</button>
        </div>
        <small data-mixed hidden>不同项目的记录不能关联同一任务。</small>
      </div>
    </fieldset>`;
    updateSelection();
    dialog.scrollTop = 0;
  }

  async function compare() {
    const fieldset = body.querySelector("fieldset");
    fieldset.disabled = true;
    const status = body.querySelector("[role=status]");
    status.textContent = "正在比较标题，未处理任何记录…";
    try {
      const { data } = await formTool(invoke)("inspect_followups", { ids: items.map(item => item.id), group_similar: true });
      if (!live() || !fieldset.isConnected) return;
      const result = followupGroups(items, data);
      Object.assign(batch, result);
      batch.notice = result.groups.length ?
        `找到 ${result.groups.length} 组相似进展。请核对原消息，最新进展也可能仍需跟进。` :
        "没有找到把握较大的相似项。仍可手动勾选。";
      showBatch();
    } catch (err) {
      if (!live() || !fieldset.isConnected) return;
      fieldset.disabled = false;
      if (err.type === "followup_changed" || err.type === "followup_unavailable") return list(err.message);
      status.textContent = err.message;
    }
  }

  function confirmSelection(action, task) {
    const rows = picked();
    if (!rows.length) return;
    const label = { link: "关联任务", handled: "标为已跟进", ignore: "忽略" }[action];
    body.innerHTML = `<fieldset>
      <h3>确认${label} · ${rows.length} 条</h3>
      ${task ? `<strong>将关联到 #${esc(task.id)} ${esc(task.title)}</strong>` : ""}
      <div role="status">仅更新你的跟进清单，不改群消息或任务。可在「已处理」逐条恢复。</div>
      <div>${rows.map(row => `<div class="followup-check"><strong>${esc(row.title || row.content)}</strong>${followupMeta(row, ui)}</div>`).join("")}</div>
      <div class="followup-controls">
        <button class="btn" data-back>返回选择</button>
        <button class="btn primary" data-confirm>确认${label}</button>
      </div>
    </fieldset>`;
    dialog.scrollTop = 0;
    body.querySelector("[data-confirm]").onclick = () => {
      const refs = rows.map(({ id, version }) => ({ id, version }));
      return review("batch", { action, items: refs, task_id: task?.id }, `已处理 ${refs.length} 条，可在「已处理」查看。`);
    };
    body.querySelector("[data-back]").focus({ preventScroll: true });
  }

  body.addEventListener("change", event => {
    if (!batch || !event.target.matches("[data-pick]")) return;
    const id = Number(event.target.dataset.pick);
    if (event.target.checked) batch.selected.add(id);
    else batch.selected.delete(id);
    updateSelection();
  });

  body.addEventListener("click", event => {
    const button = event.target.closest("button");
    if (!button || !live() || dialog.getAttribute("aria-busy") === "true") return;
    const data = button.dataset;
    if (data.view) { view = data.view; offset = 0; return list(); }
    if ("back" in data) return batch ? showBatch() : list();
    if ("exit" in data || "batch" in data) {
      batch = "batch" in data ? {} : null;
      offset = focus = 0;
      return list();
    }
    if ("reload" in data) return list();
    if (body.getAttribute("aria-busy") === "true") return;
    if (data.page) {
      if (choosing) return choose(choosing, search, Number(data.page));
      offset = Number(data.page);
      return list();
    }
    if (data.link && choosing) {
      const task = options.find(row => row.id === Number(data.link));
      if (!task) return;
      if (batch) return confirmSelection("link", task);
      return review(choosing.id, { action: "link", task_id: task.id }, "已关联任务，可在「已处理」查看进度。");
    }
    if (batch) {
      if ("compare" in data && invoke) return compare();
      if ("earlier" in data) {
        const group = batch.groups[Number(data.earlier)];
        group.forEach((item, i) => {
          if (i) batch.selected.add(item.id);
          else batch.selected.delete(item.id);
          body.querySelector(`[data-pick="${item.id}"]`).checked = i > 0;
        });
        return updateSelection();
      }
      if (data.review === "link") {
        const rows = picked();
        return choose({ title: `为 ${rows.length} 条记录关联同一任务`, project_id: rows.find(r => r.project_id)?.project_id });
      }
      if (data.review) return confirmSelection(data.review);
      return;
    }
    const item = items.find(row => row.id === Number(button.closest("[data-item]")?.dataset.item));
    if (!item) return;
    if ("choose" in data || "hint" in data) return choose(item, item.suggested_id ? "#" + item.suggested_id : "");
    if ("handled" in data) return review(item.id, { action: "handled" }, "已记录跟进时间，可在「已处理」恢复。");
    if ("ignore" in data) return review(item.id, { action: "ignore" }, "已忽略，可在「已处理」恢复。");
    if ("restore" in data) return review(item.id, { action: "restore", review_id: item.review_id }, "已恢复到待处理。");
    if ("open" in data) { dialog.close(); openTask(item.task_id); }
    if ("create" in data && ui.canCreate) {
      dialog.addEventListener("close", () => { if (!signal.aborted) startTask(item); }, { once: true });
      dialog.close();
    }
  });
  list();
}
