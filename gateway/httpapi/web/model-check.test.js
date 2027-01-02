'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');

function owner() {
  return {
    me: { is_superadmin: true }, currentModel: 'saved', ai: { current_model:'saved' },
    session: new AbortController(),
  };
}

test('a manual test uses the saved model once and ignores an older call after model switch', async () => {
  const { checkSavedModel, modelIndicator } = await import('./model-check.js');
  const user = owner();
  const waiting = Promise.withResolvers();
  let requests = 0;
  const api = async (path, opts) => {
    requests++;
    assert.equal(path, '/api/admin/ai-settings/test');
    assert.deepEqual(JSON.parse(opts.body), { model:'saved' });
    return waiting.promise;
  };
  const refresh = () => {};
  assert.equal(modelIndicator(user).label,'AI 未验证');
  const pending = checkSavedModel(user, api, refresh);
  await checkSavedModel(user, api, refresh);
  user.currentModel = 'next';
  waiting.resolve({ ok:true, model:'saved', checked_at:new Date().toISOString() });
  await pending;
  assert.equal(requests, 1);
  assert.equal(user.testingModel, false);
  assert.equal(modelIndicator(user).label, 'AI 未验证');
});

test('model reports show results with timestamps, safely render text and keep newer calls', async () => {
  const { checkSavedModel, modelIndicator, modelReport } = await import('./model-check.js');
  const user = owner();
  const result = { model:'saved', source:'test', ok:false, message:'<error>', checked_at:'2026-10-01T13:20:30Z', elapsed_ms:78 };
  const display = {esc:t=>t.replace('<','&lt;'),fmtTime:t=>t.slice(11,16)};
  await checkSavedModel(user, async ()=>result, ()=>{});
  assert.equal(modelIndicator(user).color, 'red');
  assert.match(modelReport(user,display),/连接测试 · 13:20 · 78 ms\n&lt;error>/);
  user.modelObservation = { ...result, source:'turn', checked_at:'2026-10-01T13:21:30Z', ok:true };
  await checkSavedModel(user, async ()=>result, ()=>{});
  assert.equal(modelIndicator(user).color, 'green');
  assert.match(modelReport(user,display),/对话调用 · 13:21/);
  user.me.is_superadmin = false;
  await checkSavedModel(user, async ()=>assert.fail(), ()=>{});
  assert.equal(modelIndicator(user).label, '控制台在线');
});

test('failed connection checks preserve the last confirmed result and release controls', async () => {
  const { checkSavedModel, modelIndicator } = await import('./model-check.js');
  const user = owner();
  const states = [];
  await checkSavedModel(user, async () => { throw new Error('请刷新'); }, error => states.push([user.testingModel, error]));
  assert.deepEqual(states, [[true, undefined], [false, '请刷新']]);
  assert.equal(modelIndicator(user).label,'AI 未验证');
});

test('worker status distinguishes a polling heartbeat, live socket and first connection', async () => {
  const { workerConnection } = await import('./model-check.js');
  const now = Date.parse('2026-09-23T00:01:01Z');
  const worker = { status: 'active', last_seen: '2026-09-23T00:01:00Z' };
  assert.equal(workerConnection(worker, now), '最近活跃');
  assert.equal(workerConnection(worker, now + 64000), '最近活跃');
  assert.equal(workerConnection(worker, now + 88999), '最近活跃');
  assert.equal(workerConnection(worker, now + 89000), '离线');
  assert.equal(workerConnection({ last_seen: null }, now), '待接入');
  assert.equal(workerConnection({ online: true }, now), '在线');
  assert.equal(workerConnection({ online: true, status: 'disabled' }, now), '已停用');
});

test('worker model settings separate configuration from real calls and collapse duplicate hints', async () => {
  const { workerRoutes } = await import('./model-check.js');
  const esc = text => text.replaceAll('<', '&lt;');
  const unavailable = { configured: false, detail: '配置 ai.base_url <example>' };
  assert.equal(workerRoutes(undefined, esc), '');
  const merged = workerRoutes({ builtin: unavailable, codex: unavailable }, esc);
  assert.equal(merged.match(/ai\.base_url/g)?.length, 1);
  assert.doesNotMatch(merged, /<example>/);
  const mixed = workerRoutes({ builtin: unavailable, codex: { configured: true, detail: 'Responses' } }, esc);
  assert.match(mixed, /内置智能体.*未就绪.*Codex.*已配置.*Responses/);
  assert.doesNotMatch(mixed, /已验证|最近成功/);
});

test('worker count, queue summary and connection share the hub heartbeat decision', async () => {
  const { workerSummary } = await import('./model-check.js');
  const worker = {
    id: 12, recently_active: true, last_seen: '2000-01-01T00:00:00Z', requires_upgrade: true,
    capability: { Engine: 'builtin', OS: 'linux', Arch: 'arm64', Metadata: { worker_version: 'v1' } },
    activity: { queued: 2, claimed: 1, retrying: 0, awaiting_input: 3 },
  };
  const s = workerSummary(worker);
  assert.equal(s.active, true);
  assert.equal(s.connection, '最近活跃');
  assert.equal(s.platform, 'linux / arm64');
  assert.equal(s.version, 'v1');
  assert.equal(s.queue, '已领取 1 · 排队 2 · 待补充 3');
  assert.equal(s.source, '中枢');
  assert.equal(s.upgrade, true);
  const cold = workerSummary({ ...worker, recently_active: false, last_seen: new Date().toISOString() });
  assert.equal(cold.active, false);
  assert.equal(cold.connection, '离线');
  const disabled = workerSummary({ ...worker, status: 'disabled', online: true });
  assert.equal(disabled.active || disabled.upgrade, false);
  assert.equal(workerSummary({ capability: { engine: 'constructor' } }).label, 'constructor');
});

test('worker diagnostics keep local execution, central review and past usage distinct', async () => {
  const { workerDiagnostics, workerRoutes } = await import('./model-check.js');
  const display = { esc: t => t.replaceAll('<', '&lt;'), fmtTime: t => t && '12:34' };
  const routes = { builtin: { model: '<saved>', configured: true, detail: 'Responses' } };
  const worker = {
    online: true, capability: { engine: 'claude', metadata: { model_source: 'local', worker_version: '<build>' } },
    activity: { last_model: '<observed>', last_usage_at: '2026-12-29T12:34:00Z', retrying: 1 },
  };
  const html = workerDiagnostics(worker, routes, display);
  assert.match(html, /执行模型.*由工作机本地 CLI 选择.*独立验收.*&lt;saved>.*上次中枢调用.*&lt;observed> · 12:34/);
  assert.match(html, /待重试 1.*&lt;build>/);
  assert.doesNotMatch(html + workerRoutes(routes, display.esc), /<saved>|<observed>|<build>/);
  assert.match(workerDiagnostics({ activity: {} }, routes, display), /近 30 天无用量记录.*暂无待处理执行/);
  assert.doesNotMatch(workerDiagnostics({}, null, display), /调用|验收|队列/);
  assert.match(workerDiagnostics({ online:true, requires_upgrade: true }, null, display), /保留原绑定.*普通命令.*nbco-worker doctor/);
  const offline = workerDiagnostics({ requires_upgrade:true, last_seen:'2025-06-01' }, null, display);
  assert.match(offline, /离线.*上次上报.*重新连接.*nbco-worker doctor/);
  assert.doesNotMatch(offline, /仍可领取/);
  assert.match(workerDiagnostics({ binding_expires_at:'2027-01-01' }, null, display), /首次绑定/);
  assert.match(workerDiagnostics({ activity:{queued:1} }, null, display), /有任务等待.*尚未收到首次心跳/);
});

test('manually held runs remain distinct from an active retry', async () => {
  const { workerSummary } = await import('./model-check.js');
  assert.equal(workerSummary({activity:{paused:2,retrying:1}}).queue, '待重试 1 · 已暂停派发 2');
});

test('binding, a pending replacement and actual contact are independent', async () => {
  const { workerConnection, workerDiagnostics, workerSummary } = await import('./model-check.js');
  const view = w => workerDiagnostics(w, null, { esc:String, fmtTime:String });
  const first = { status:'active', bound:false };
  assert.equal(workerConnection(first), '待绑定');
  assert.equal(workerSummary(first).needsAttention, false);
  assert.equal(workerSummary({ ...first, activity:{queued:1} }).needsAttention, true);
  assert.match(view(first), /未绑定.*申请补发/s);
  assert.doesNotMatch(view(first), /doctor|service-status|保留原绑定/);
  const issued = { ...first, binding_expires_at:'2027-01-01' };
  assert.match(view(issued), /查看绑定码/);
  const bound = { ...issued, bound:true };
  assert.equal(workerConnection(bound), '待连接');
  assert.match(view(bound), /已绑定.*首次心跳.*doctor.*service-status/s);
  assert.doesNotMatch(view(bound), /首次绑定|申请补发/);
  assert.equal(workerConnection({ ...bound, online:true }), '在线');
  assert.equal(workerConnection({ ...bound, recently_active:true }), '最近活跃');
  const offline = { ...bound, last_seen:'2024-01-01', recently_active:false };
  assert.equal(workerConnection(offline), '离线');
  assert.match(view(offline), /原工作机.*service-status/);
  assert.doesNotMatch(view({ ...offline, bound:false, requires_upgrade:true }), /保留原绑定|doctor|service-status/);
  assert.doesNotMatch(view({ ...offline, status:'disabled' }), /绑定状态|doctor|service-status/);
});

test('engine discovery is distinct from the live model and ignores untrusted program labels', async () => {
  const { workerSummary, workerDiagnostics } = await import('./model-check.js');
  const worker = { online: true, capability: { Engine: 'codex', Metadata: {
    model_source: 'central', installed_engines: ['claude', 'constructor', 'dsh', 'dsh', '/private', 'codex'],
  } } };
  const s = workerSummary(worker);
  assert.equal(s.label, 'Codex');
  assert.deepEqual(s.installed, ['Codex', 'Claude', 'DeepSeek Harness']);
  const display = { esc: x => x, fmtTime: () => '' };
  const html = workerDiagnostics(worker, { builtin: { model: 'fixture' } }, display);
  assert.match(html, /执行引擎.*Codex.*检测到的程序.*Claude、DeepSeek Harness.*执行模型.*中枢 · fixture/);
  assert.doesNotMatch(html, /constructor|private/);
  assert.match(html, /不验证登录/);
  assert.equal(workerSummary({ capability: { engine: 'dsh' } }).label, 'DeepSeek Harness');
  assert.doesNotMatch(workerDiagnostics({}, null, display), /检测到的程序/);
});

test("policy and observed routes are separate from manual API connectivity", async () => {
  const { privateRouteText, modelReport } = await import("./model-check.js");
  assert.match(privateRouteText("codex_first"), /绑定.*Codex.*额度.*API/);
  assert.match(privateRouteText("api_model_override"), /当前模型.*API.*默认模型/);
  assert.doesNotMatch(privateRouteText("api"), /Codex/);
  const user = owner();
  const display = {esc: s => String(s).replaceAll("<", "&lt;"), fmtTime: () => "12:00"};
  const observed = {model:"saved", source:"turn", ok:true, checked_at:"2026-10-01T13:20:30Z",message:"收到"};
  user.modelObservation = {...observed, route:"codex", repair_route:"api"};
  assert.match(modelReport(user,display), /Codex.*API 整理/);
  user.modelObservation = {...observed, route:"api", reason:"quota_retry"};
  assert.match(modelReport(user,display), /API.*额度复核/);
  user.modelObservation = {...observed, route:"<bad>", reason:"<bad>"};
  assert.doesNotMatch(modelReport(user,display), /<bad>/);
  user.modelObservation = {...observed, source:"test", route:"api"};
  assert.match(modelReport(user,display), /API 连接测试/);
});

test("worker diagnostics use connection and model source codes independently of labels", async () => {
  const {workerConnectionState, workerSummary} = await import("./model-check.js");
  for (const [worker, code] of [
    [{status:"disabled",online:true},"disabled"], [{online:true},"online"],
    [{recently_active:true},"recent"], [{bound:false},"unbound"], [{bound:true},"connecting"],
    [{},"unknown"], [{last_seen:"2023-01-01",recently_active:false},"offline"],
  ]) {
    assert.equal(workerConnectionState(worker),code);
    const s = workerSummary(worker);
    assert.equal(s.connectionState,code);
    assert.equal(s.active,["online","recent"].includes(code));
    assert.equal(s.needsAttention,code==="offline");
  }
  assert.equal(workerSummary({capability:{engine:"builtin"}}).sourceMode,"central");
  assert.equal(workerSummary({capability:{metadata:{model_source:"local"}}}).sourceMode,"local");
});
