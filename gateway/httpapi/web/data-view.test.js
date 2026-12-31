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
