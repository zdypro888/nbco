import { statusAppearance, materialAppearance } from "./shell.js";
import { materialSummary } from "./library.js";

// The page stores column choices, never rows. Reads belong to the current
// ihtml mount (including its auth renewal and cancellation on destroy).
const clients = new WeakMap();
const pageSize = 20;
const identifier = /^[a-z][a-z0-9_]*$/;
const dateFormat = new Intl.DateTimeFormat("zh-CN", { dateStyle: "medium", timeStyle: "short" });

export function viewPath({ source, filters = [] }, search, offset) {
  if (!identifier.test(source) || !Number.isInteger(offset) || offset < 0 || offset > 10000) throw Error("视图参数无效");
  // Read one extra row to establish whether there really is another page.
  const params = new URLSearchParams({ limit: pageSize + 1, offset });
  if (search) params.set("q", search);
  for (const { field, value } of filters) {
    if (!identifier.test(field) || params.has(`filter.${field}`) || !value) throw Error("视图筛选条件无效");
    params.set(`filter.${field}`, value);
  }
  return `/api/data/${source}?${params}`;
}

export function viewValue(value, format) {
  if (value == null || value === "") return "—";
  if (typeof value === "boolean") return value ? "是" : "否";
  if (format === "datetime" && typeof value === "string" && Number.isFinite(Date.parse(value))) return dateFormat.format(new Date(value));
  if (format === "number" && typeof value === "number") return value.toLocaleString("zh-CN", { maximumFractionDigits: 20 });
  return typeof value === "object" ? JSON.stringify(value) : String(value);
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
}

// These are the host's existing read-only deep links. Generated columns can
// expose a stable record number, never supply a destination or an action.
const destinations = new Map([
  ["task_id", ["tasks", "task", "打开任务"]],
  ["schedule_id", ["schedules", "schedule", "打开提醒"]],
  ["assignee_id", ["tasks", "assignee_id", "查看负责人任务"]],
  ["project_id", ["tasks", "project_id", "查看项目任务"]],
]);

export function recordLink(field, id) {
  const target = destinations.get(field);
  if (!target || !["number", "string"].includes(typeof id) ||
      !/^[1-9][0-9]*$/.test(String(id)) || !Number.isSafeInteger(Number(id))) return null;
  const [view, key, label] = target;
  return { href: `/?view=${view}&${key}=${id}`, label: `${label} #${id}` };
}

export function cellValue(source, field, value, format) {
  if (field === "status" && typeof value === "string" && value) {
    if (source === "tasks") return statusAppearance(value)[1];
    if (source === "material_cases" || source === "work_evidence") return materialAppearance(value)[1];
  }
  if (source === "material_cases" && field === "files" && Array.isArray(value)) {
    return value.map(file => file.original_name).join("、") || "—";
  }
  return viewValue(value, format);
}

// Describe what the server actually returned. Draft input and a generated
// title may each differ from the query behind the currently visible rows.
export function viewScope(spec, response, search) {
  const filters = spec.filters || [];
  const parts = ["数据范围"];
  const scope = { company: "全公司", personal: "仅本人", authorized: "我可查看的记录" };
  const mine = response.filters?.mine === "true";
  if (mine) parts.push(scope.personal);
  else if (Object.hasOwn(scope, response.visibility)) parts.push(scope[response.visibility]);
  if (response.source === "material_cases" && Number.isSafeInteger(response.file_links)) {
    parts.push(materialSummary({ ...response, mine }).summary);
  }
  const lines = [response.source_description || response.source];
  if (filters.length) parts.push(`${filters.length} 项固定筛选`);
  for (const { field, value } of filters) {
    const label = spec.columns.find(c => c.field === field)?.label;
    const key = label ? `${label} (${field})` : field;
    const display = cellValue(spec.source, field, value);
    lines.push(`${key} = ${display}${display === value ? "" : " (" + value + ")"}`);
  }
  if (search) {
    parts.push("已搜索");
    lines.push(`关键词「${search}」`);
  }
  return { summary: parts.join(" · "), lines };
}

function table(view, rows) {
  const table = element("table");
  table.setAttribute("aria-label", view.title);
  const head = table.createTHead().insertRow();
  for (const col of view.columns) {
    const th = element("th", col.label);
    th.scope = "col";
    head.append(th);
  }
  const body = table.createTBody();
  for (const row of rows) {
    const tr = body.insertRow();
    for (const col of view.columns) {
      const td = tr.insertCell();
      td.dataset.label = col.label;
      const value = Object.hasOwn(row, col.field) ? row[col.field] : null;
      const link = recordLink(col.field, value);
      if (link) {
        const a = element("a", "#" + value);
        a.href = link.href;
        a.title = link.label;
        a.setAttribute("aria-label", link.label);
        td.append(a);
      } else td.textContent = cellValue(view.source, col.field, value, col.format);
    }
  }
  return table;
}

function showView(node, client, spec) {
  const heading = element("h2", spec.title);
  const form = element("form");
  const field = element("input");
  field.type = "search";
  field.maxLength = 200;
  field.placeholder = "搜索记录";
  field.setAttribute("aria-label", "搜索" + spec.title);
  const find = element("button", "搜索");
  const refresh = element("button", "刷新");
  refresh.type = "button";
  form.append(field, find, refresh);
  const header = element("header");
  header.append(heading, form);
  const scope = element("details", undefined, "view-scope");
  const summary = element("summary");
  const explanation = element("div");
  scope.append(summary, explanation);
  scope.hidden = true;
  const content = element("div", undefined, "view-rows");
  content.tabIndex = 0;
  content.setAttribute("role", "region");
  content.setAttribute("aria-label", spec.title);
  const status = element("span");
  status.setAttribute("role", "status");
  content.onclick = event => {
    if (event.target.closest("a") && client.chat.busy && !event.ctrlKey && !event.metaKey && !event.shiftKey) {
      event.preventDefault();
      status.textContent = "页面助手还在处理，请稍后再打开记录。";
    }
  };
  const back = element("button", "上一页");
  const next = element("button", "下一页");
  const footer = element("footer");
  footer.append(status, back, next);
  node.replaceChildren(header, scope, content, footer);
  let request;
  let query = "";
  let offset = 0;
  const load = async (start, search) => {
    request?.abort();
    request = new AbortController();
    const { signal } = request;
    query = search;
    offset = start;
    back.disabled = next.disabled = true;
    status.textContent = "正在读取…";
    content.setAttribute("aria-busy", "true");
    refresh.textContent = "刷新";
    try {
      const data = await client.http.get(viewPath(spec, query, offset), { signal });
      if (signal.aborted) return;
      if (data.source !== spec.source || data.offset !== start || !Array.isArray(data.rows)) throw Error("无效响应");
      const info = viewScope(spec, data, query);
      summary.textContent = info.summary + " · " + new Date().toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" }) + " 读取";
      explanation.replaceChildren(...info.lines.map(line => element("div", line)));
      scope.hidden = false;
      const rows = data.rows.slice(0, pageSize);
      const total = Number.isSafeInteger(data.total) ? data.total : null;
      const more = total == null ? data.rows.length > pageSize : start + rows.length < total;
      const capped = more && start + pageSize > 10000;
      next.disabled = !more || capped;
      const range = rows.length ? `第 ${start + 1}–${start + rows.length} 条` : "本页无记录";
      status.textContent = range + (total == null ? "" : ` · 共 ${total} 条`) + (capped ? " · 请缩小搜索范围" : "");
      const empty = total > 0 ? "本页已无记录，请返回上一页。" : query ? "没有匹配的记录，试试其他关键词。" : "当前范围内暂无记录。";
      content.replaceChildren(rows.length ? table(spec, rows) : element("p", empty));
      content.scrollLeft = 0;
    } catch (err) {
      if (signal.aborted) return;
      scope.hidden = true;
      explanation.replaceChildren();
      const denied = [401, 403, 404].includes(err.status);
      const reason = err.status === 400 ? "查询条件无效，请核对数据源的字段和可选值。" : "暂时无法读取数据，请重试。";
      content.replaceChildren(element("p", denied ? "数据源已不可用或当前账号无权查看。" : reason));
      status.textContent = "读取失败";
      refresh.textContent = "重试";
      next.disabled = true;
    } finally {
      if (!signal.aborted) {
        back.disabled = offset === 0;
        content.removeAttribute("aria-busy");
      }
    }
  };
  form.onsubmit = event => { event.preventDefault(); void load(0, field.value.trim()); };
  field.oninput = () => { if (query && !field.value) void load(0, ""); };
  back.onclick = () => load(offset - pageSize, query);
  next.onclick = () => load(offset + pageSize, query);
  refresh.onclick = () => load(offset, query);
  void load(0, "");
  return () => request?.abort();
}

export function bindDataViews(host, client) {
  clients.set(host, client);
  if (customElements.get("nbco-data-view")) return;
  customElements.define("nbco-data-view", class extends HTMLElement {
    connectedCallback() {
      // The layout editor may reparent an item in the same tick.
      const client = clients.get(this.closest("#ihtmlWorkspace"));
      if (!client || this.stop) return;
      try {
        this.spec ??= JSON.parse(this.querySelector(":scope > template").content.textContent);
        this.stop = showView(this, client, this.spec);
      } catch {
        this.textContent = "视图配置无效，请让助手检查数据源和列。";
      }
    }
    disconnectedCallback() {
      queueMicrotask(() => {
        if (this.isConnected) return;
        this.stop?.();
        this.stop = null;
      });
    }
  });
}
