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
