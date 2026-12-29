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
  assert.equal(workerConnection(worker, now + 60000), '离线');
  assert.equal(workerConnection({ last_seen: null }, now), '尚未连接');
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
