import { avatar } from "./shell.js";

const pageSize = 25;

export function newDirectory(filters = {}) {
  return { filters, cursor: 0, previous: [], next: 0 };
}

export function moveDirectory(page, direction) {
  if (direction === "next" && page.next) {
    return { ...page, cursor: page.next, previous: [...page.previous, page.cursor], next: 0 };
  }
  if (direction === "previous" && page.previous.length) {
    return { ...page, cursor: page.previous.at(-1), previous: page.previous.slice(0, -1), next: 0 };
  }
  return page;
}

export async function readDirectory(route, page, api) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(page.filters)) {
    if (value) params.set(key, value);
  }
  if (route === "files") {
    params.set("scope", "library");
    params.set("limit", pageSize);
    if (page.cursor) params.set("before", page.cursor);
    const data = await api(`/api/files?${params}`);
    return { page: { ...page, next: data.next_before || 0 }, files: data.files || [], intakes: data.intakes || [] };
  }
  // The member API returns the offset immediately after the page even at EOF.
  // Ask for one extra row to know whether the user can advance.
  params.set("limit", pageSize + 1);
  params.set("offset", page.cursor);
  const days = Number(page.filters.work_days || 30);
  params.set("work_days", days);
  const data = await api(`/api/users?${params}`);
  const rows = data.users || [];
  const next = rows.length > pageSize && page.cursor < 10000 ? page.cursor + pageSize : 0;
  const results = new Map((data.work_results || []).map(row => [row.user_id, row]));
  const users = rows.slice(0, pageSize).map(user => {
    const work = results.get(user.user_id);
    return work ? { ...user, work: { ...work, days } } : user;
  });
  return { page: { ...page, next }, users };
}

export function directorySearch(route, page, esc) {
  const files = route === "files";
  const { filters } = page;
  const hint = files ? "文件名或 #编号" : "搜索成员";
  const select = (name, label, choices) => `<select name="${name}" aria-label="${label}">
    ${choices.map(([value, title]) => `<option value="${value}" ${value === filters[name] ? "selected" : ""}>${title}</option>`).join("")}
  </select>`;
  return `<form class="board-search directory-search" id="directory-search" tabindex="-1" role="search" aria-label="${files ? "查找文件" : "查找成员"}">
    <input type="search" aria-label="${hint}" name="q" placeholder="${hint}" maxlength="200" value="${esc(filters.q || "")}">
    ${files ? "" : select("kind", "成员类型", [["", "全部类型"], ["human", "员工"], ["worker", "AI 员工"]]) +
      select("status", "成员状态", [["", "全部状态"], ["active", "活跃"], ["disabled", "已停用"]]) +
      select("work_days", "成果统计周期", [["", "近 30 天"], ["7", "近 7 天"], ["90", "近 90 天"]])}
    <button type="submit" class="btn directory-submit">查找</button>
    ${Object.values(filters).some(Boolean) ? '<button type="button" class="btn subtle" data-action="directory-reset">重置</button>' : ""}
  </form>`;
}

export function directoryPager(page, size) {
  if (!page.previous.length && !page.next) return "";
  return `<footer class="board-pager" aria-label="列表翻页">
    <span role="status">第 ${page.previous.length + 1} 页 · ${size} 项</span>
    <button class="btn" data-action="directory-previous" ${page.previous.length ? "" : "disabled"}>上一页</button>
    <button class="btn" data-action="directory-next" ${page.next ? "" : "disabled"}>下一页</button>
  </footer>`;
}

function taskLink(key, id, label, name, esc) {
  return `<a href="?view=tasks&amp;${key}=${id}" class="task-link" data-action="${key === "task" ? "open-task" : "open-scope"}"
    data-id="${id}" data-name="${esc(name)}">${esc(label)}</a>`;
}

function downloadButton(id, name, { esc, icon }) {
  return `<button class="icon-btn" aria-label="下载 ${esc(name)}" title="下载" data-action="download-file" data-id="${id}" data-filename="${esc(name)}">${icon("download")}</button>`;
}

function workDetails(row, esc) {
  if (!row) return "";
  const period = `近 ${row.days} 天`;
  const results = [];
  if (row.accepted || row.returned) results.push(`验收通过 ${row.accepted}`, `退回 ${row.returned}`);
  if (row.self_closed) results.push(`自行归档 ${row.self_closed}`);
  if (row.independent_jobs) results.push(`${row.is_worker ? "独立执行成功" : "委托工作机成功"} ${row.independent_jobs}`);
  if (!results.length && !row.open && !row.pending_review) {
    return `<span class="member-work task-caption">${esc(period)}暂无交付记录</span>`;
  }
  const summary = [period, ...results].join(" · ");
  const queue = [`当前未提交 ${row.open}`, row.overdue && `逾期 ${row.overdue}`,
    row.waiting_input && `待补充 ${row.waiting_input}`, `待验收 ${row.pending_review}`].filter(Boolean).join(" · ");
  if (!results.length) return `<span class="member-work">${esc(queue)}</span>`;
  const first = row.first_reviewed ? `首次通过 ${row.first_passed}/${row.first_reviewed}` : "无首次验收";
  const timely = row.timed ? `按时提交 ${row.on_time}/${row.timed}` : "无可核对的提交时限";
  const missing = row.missing_submission ? `（另有 ${row.missing_submission} 项缺提交时间）` : "";
  const review = row.accepted || row.returned ? `<div>${esc(first + " · " + timely + missing)}</div>
    <div class="task-caption">同一任务可先退回再通过。按时提交只统计已通过且有截止和提交时间的任务。</div>` : "";
  return `<details class="member-work"><summary>${esc(summary)}</summary>${review}<div>${esc(queue)}</div></details>`;
}

export function memberRows(users, { esc, statusPill, fmtTime }) {
  if (!users.length) return '<div class="empty" role="status">没有符合条件的可见成员。</div>';
  return users.map(user => {
    const info = user.info || {};
    const details = [`#${user.user_id}`, user.is_worker ? "AI 员工" : "员工", user.is_superadmin ? "超级管理员" : "",
      info.position || info.role, info.group || info.department].filter(Boolean);
    return `<div class="directory-row member-row">
      ${avatar(user.name, esc)}
      <div class="directory-main"><strong>${esc(user.name)}</strong>
        <span class="task-caption">${esc(details.join(" · "))}</span>
      </div>
      <div class="directory-side">${statusPill(user.status)}<span class="task-caption">${fmtTime(user.created_at)}</span></div>
      ${workDetails(user.work, esc)}
      ${taskLink("assignee_id", user.user_id, "负责任务", user.name, esc)}
    </div>`;
  }).join("");
}

export function resourceRows(items, ui) {
  if (!items.length) return '<div class="empty" role="status">没有匹配的任务、文件或项目。</div>';
  const { esc, statusPill, fmtTime } = ui;
  return items.map(({ kind, id, name, state, created_at }) => {
    const type = { task: "任务", file: "文件", project: "项目" }[kind] || kind;
    const label = kind === "task" ? taskLink("task", id, name, name, esc) : esc(name);
    return `<div class="directory-row">
      <div class="directory-main"><strong>${label}</strong>
        <span class="task-caption">${esc(type)} #${id} · ${fmtTime(created_at)}</span>
      </div>
      ${state && kind !== "file" ? statusPill(state) : ""}
      ${kind === "file" ? downloadButton(id, name, ui) : ""}
      ${kind === "project" ? taskLink("project_id", id, "项目任务", name, esc) : ""}
    </div>`;
  }).join("");
}

export function fileRows(state, allowSelect, ui) {
  const { esc, fmtTime, fmtBytes, typeLabel } = ui;
  if (!state.files.length) return `<div class="empty" role="status">${state.directory.files.filters.q ?
    "没有找到匹配的文件，请换个文件名或输入 #编号。" : "还没有文件。上传的资料、任务附件和助手保存的文件都会出现在这里。"}</div>`;
  return state.files.map(file => {
    const current = state.selected?.kind === "file" && Number(state.selected.id) === file.id;
    const type = ({ task_delivery: "任务交付", toolbox: "助手产物", receipt: "费用凭据", expense_report: "费用月报" })[file.purpose] || typeLabel(file);
    return `<div class="directory-row file-row">
      ${allowSelect ? `<input type="checkbox" aria-label="选择 ${esc(file.original_name)}" data-action="toggle-file" data-id="${file.id}" ${state.selectedFiles.has(file.id) ? "checked" : ""}>` : ""}
      <button class="directory-main" data-select-kind="file" data-id="${file.id}" aria-pressed="${current}" aria-controls="inspector">
        ${ui.icon("file-description")}<strong>${esc(file.original_name)}</strong>
        <span class="task-caption">#${file.id} · ${esc(type)} · ${fmtBytes(file.size_bytes)} · ${fmtTime(file.created_at)}</span>
      </button>
      ${downloadButton(file.id, file.original_name, ui)}
    </div>`;
  }).join("");
}

const materialLimit = 8;

export async function readMaterials(api, offset = 0, mine = false) {
  const params = new URLSearchParams({ "filter.active": "true", limit: materialLimit, offset });
  if (mine) params.set("filter.mine", "true");
  const page = await api(`/api/data/material_cases?${params}`);
  if (!Array.isArray(page.rows) || page.offset !== offset || !Number.isSafeInteger(page.total) ||
      !Number.isSafeInteger(page.mine_total) || !Number.isSafeInteger(page.file_links)) {
    throw Error("未能核对材料数量，请刷新页面。");
  }
  // Another user may have processed the last entries while we paged.
  if (offset && !page.rows.length) return readMaterials(api, 0, mine);
  const rows = page.rows.map(row => ({
    ...row, id: row.case_id,
    files: row.files.map(file => ({ ...file, id: file.file_id })),
  }));
  return { ...page, rows, mine };
}

export function ownMaterial(item, userID) {
  return item.owner_action !== false && item.source !== "workflow" && !item.task_id && !item.worker_run_id &&
    item.owner_id === userID && item.files?.length > 0;
}

export function visibleMaterials(state) {
  return state.materialPage?.rows || [];
}

export function materialSummary(page) {
  const company = page.visibility === "company" && !page.mine;
  const title = company ? "全公司待处理材料" : "我的待处理材料";
  const summary = `${page.total} 组 · ${page.file_links} 个文件` + (company ? ` · 我的 ${page.mine_total} 组` : "");
  return { title, summary };
}

export function materialPager(page) {
  if (!page.offset && !page.has_more) return "";
  const end = page.offset + page.rows.length;
  const capped = end > 10000 && page.has_more;
  return `<footer class="board-pager" aria-label="待处理材料翻页">
    <span role="status">第 ${page.offset + 1}–${end} 组，共 ${page.total} 组${capped ? " · 已达翻页上限" : ""}</span>
    <button type="button" class="btn" data-action="material-page" data-offset="${Math.max(0, page.offset - materialLimit)}" ${page.offset ? "" : "disabled"}>上一页</button>
    <button type="button" class="btn" data-action="material-page" data-offset="${end}" ${page.has_more && !capped ? "" : "disabled"}>下一页</button>
  </footer>`;
}

export function materialRows(state, allowSelect, { esc, fmtTime, materialStatusPill }) {
  return visibleMaterials(state).map(item => {
    const files = item.files || [];
    const names = files.map(f => f.original_name).join("、");
    const title = item.title || names || "未命名材料";
    const own = ownMaterial(item, state.me.id);
    const selected = own && files.every(f => state.selectedFiles.has(f.id));
    const tag = own ? "button" : "div";
    const active = state.selected?.kind === "file" && Number(state.selected.id) === files[0]?.id;
    return `<div class="directory-row">
      ${allowSelect && own ? `<input type="checkbox" aria-label="选择 ${esc(title)}" data-action="toggle-material" data-id="${item.id}" ${selected ? "checked" : ""}>` : ""}
      <${tag} class="directory-main" ${own ? `data-select-kind="file" data-id="${files[0].id}" aria-pressed="${active}" aria-controls="inspector"` : ""}>
        <strong>${esc(title)}</strong>
        ${names && names !== title ? `<span class="task-caption">${esc(names)}</span>` : ""}
        <span class="task-caption">#${item.id} · ${esc(item.owner_name || state.me.name)} · ${files.length} 个文件 · ${fmtTime(item.created_at)}</span>
      </${tag}>
      <div class="directory-side">${materialStatusPill(item.status)}
      ${item.task_id ? taskLink("task", item.task_id, `任务 #${item.task_id}`, "", esc) : ""}</div>
    </div>`;
  }).join("");
}

export function findFile(state, id) {
  id = Number(id);
  return state.files.find(f => f.id === id) || state.selectedFiles.get(id) ||
    visibleMaterials(state).filter(item => ownMaterial(item, state.me.id)).flatMap(item => item.files).find(f => f.id === id);
}

export function setFileSelection(selection, files, checked) {
  for (const file of files) {
    if (checked) selection.set(file.id, file);
    else selection.delete(file.id);
  }
}

export function selectionList(selection, esc) {
  return [...selection.values()].map(file =>
    `<li><span>#${file.id} ${esc(file.original_name)}</span><button type="button" data-action="remove-analysis-file" data-id="${file.id}" aria-label="移除 ${esc(file.original_name)}">移除</button></li>`).join("");
}
