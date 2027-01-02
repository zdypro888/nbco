const { test } = require("node:test");
const assert = require("node:assert/strict");

test("data views build same-origin reads with a lookahead and no extra query keys", async () => {
  const {viewPath} = await import("./data-view.js");
  const spec = {source:"tasks",filters:[{field:"status", value:"x&limit=500"}]};
  const url = new URL(viewPath(spec,"   中文&offset=1",20),"https://nbco.test");
  assert.equal(url.pathname, "/api/data/tasks");
  assert.deepEqual(Object.fromEntries(url.searchParams), {
    q: "   中文&offset=1", limit: "21", offset: "20", "filter.status": "x&limit=500",
  });
  for (const source of ["/api/me", "//example.com", "..", "%2F", "users?limit=5", "a.b"]) {
    assert.throws(() => viewPath({source}, "", 0));
  }
  assert.throws(() => viewPath({...spec,filters:[...spec.filters,...spec.filters]}, "", 0));
  assert.throws(() => viewPath(spec, "", 10001));
});

test("the renderer preserves zero, false, missing values, literal text and high-precision IDs", async () => {
  const {viewValue} = await import("./data-view.js");
  for (const [v, f, expected] of [
    [null, "text", "—"], [false, "text", "否"], [0, "number", "0"], ["<img>", "text", "<img>"],
    ["invalid", "datetime", "invalid"], ["9007199254740993","number","9007199254740993"],
  ]) assert.equal(viewValue(v,f),expected);
});

test("only recognized positive record numbers can lead to existing read-only views", async () => {
  const { recordLink } = await import("./data-view.js");
  for (const [field, parameter] of [
    ["task_id", "tasks&task"], ["schedule_id", "schedules&schedule"],
    ["project_id", "tasks&project_id"], ["assignee_id", "tasks&assignee_id"],
  ]) {
    for (const id of [123, "123"]) {
      const link = recordLink(field, id);
      assert.equal(link.href, "/?view=" + parameter + "=123");
      assert.match(link.label, /#123$/);
    }
    for (const id of ["2&task=8", "001", 0, -7, [2], {}, 1.5, "9e2", "9007199254740993", "//site/"]) {
      assert.equal(recordLink(field, id), null);
    }
  }
  for (const field of ["name", "url", "next", "__proto__", "task_id&action=apply"]) assert.equal(recordLink(field, 1), null);
});

test("a submitted delivery is awaiting review, and other sources keep their own meanings", async () => {
  const { cellValue } = await import("./data-view.js");
  assert.equal(cellValue("tasks", "status", "done"), "待验收");
  assert.equal(cellValue("tasks", "status", "accepted"), "已完成");
  assert.equal(cellValue("files", "status", "done"), "done");
  assert.equal(cellValue("tasks", "title", "done"), "done");
  assert.equal(cellValue("tasks", "status", "constructor"), "constructor");
  assert.equal(cellValue("tasks", "status", null), "—");
});

test("read scope reports applied search and filters even for fields omitted from the table", async () => {
  const { viewScope } = await import("./data-view.js");
  const spec = { source: "tasks", columns: [{ field: "status", label: "进度" }] };
  const response = { source: "tasks", source_description: "当前可见任务" };
  assert.deepEqual(viewScope(spec, response, ""), { summary: "数据范围", lines: ["当前可见任务"] });
  assert.equal(viewScope(spec,{ ...response,visibility:"company" },"").summary,"数据范围 · 全公司");
  assert.equal(viewScope(spec,{ ...response,visibility:"personal" },"").summary,"数据范围 · 仅本人");
  spec.filters = [{ field: "status", value: "done" }, { field: "assignee_id", value: "7" }];
  assert.deepEqual(viewScope(spec, response, "<img>"), {
    summary: "数据范围 · 2 项固定筛选 · 已搜索",
    lines: ["当前可见任务", "进度 (status) = 待验收 (done)", "assignee_id = 7", "关键词「<img>」"],
  });
});

test("material views label effective ownership and grouped files consistently with the file center", async () => {
  const { cellValue, viewScope } = await import("./data-view.js");
  const spec = { source: "material_cases", columns: [], filters: [{ field: "mine", value: "true" }] };
  const page = { source: spec.source, visibility: "company", filters: { mine: "true" }, total: 1, mine_total: 1, file_links: 2 };
  assert.equal(viewScope(spec, page, "").summary, "数据范围 · 仅本人 · 1 组 · 2 个文件 · 1 项固定筛选");
  assert.equal(viewScope({ ...spec, filters: [] }, { ...page, filters: {}, total: 7 }, "").summary, "数据范围 · 全公司 · 7 组 · 2 个文件 · 我的 1 组");
  assert.equal(cellValue(spec.source, "files", [{ file_id: 7, original_name: "a.pdf" }, { file_id: 9, original_name: "<b>.txt" }]), "a.pdf、<b>.txt");
  assert.equal(cellValue(spec.source, "files", []), "—");
  assert.equal(cellValue(spec.source, "status", "received"), "待指令");
  assert.equal(cellValue(spec.source, "status", "constructor"), "constructor");
  assert.equal(cellValue("file_intakes", "status", "received"), "received");
});
