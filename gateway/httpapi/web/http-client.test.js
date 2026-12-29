'use strict';

const {test} = require('node:test');
const assert = require('node:assert/strict');

test('registration keeps the same candidate and request identity through transport loss', async t => {
  const {registration} = await import('./login.js');
  const calls = [];
  t.mock.method(globalThis, 'fetch', async (path, opts) => {
    calls.push({path, key:opts.headers.get('Idempotency-Key'), body:JSON.parse(opts.body)});
    assert.equal(opts.headers.has('Authorization'), false);
    if (calls.length < 3) throw new TypeError('dropped');
    return Response.json({user:{id:1}});
  });
  for (const mode of ['join', 'setup']) {
    const current = registration(mode);
    assert.match(current.token, /^[a-f0-9]{48}$/);
    if (mode === 'join') await assert.rejects(current.submit(' 陈 ', ' code '), /连接中断/);
    await current.submit(' 陈 ', ' code ');
  }
  assert.equal(calls.length,4);
  assert.ok(calls[0].key);
  assert.deepEqual(calls[0],calls[1]);
  assert.deepEqual(calls[1],calls[2]);
  assert.notEqual(calls[0].key,calls[3].key);
  assert.notEqual(calls[0].body.access_token,calls[3].body.access_token);
  assert.equal(calls[0].path,'/api/join');
  assert.equal(calls[0].body.name,'陈');
  assert.equal(calls[0].body.code,'code');
  assert.equal(calls[3].path,'/api/bootstrap');
  assert.equal('code' in calls[3].body,false);
});

test('timeouts, route cancellation and malformed success responses are distinct from business results', async t => {
  const {requestJSON} = await import('./http-client.js');
  let calls = 0;
  t.mock.method(globalThis,'fetch',async (path,{signal}) => {
    calls++;
    switch (path) {
    case 'proxy': return new Response('<h1>Login</h1>');
    case '401': return new Response('html',{status:401});
    case 'validation': return Response.json({error:'填入姓名'},{status:400});
    case '/api/ihtml/ticket': throw new TypeError('transport');
    default: return new Promise((_,reject)=>signal.addEventListener('abort',()=>reject(signal.reason),{once:true}));
    }
  });
  await assert.rejects(requestJSON('proxy'), /无法识别/);
  await assert.rejects(requestJSON('401'), {status:401});
  await assert.rejects(requestJSON('validation',{method:'POST'}),/填入姓名/);
  await assert.rejects(requestJSON('/api/ihtml/ticket',{method:'POST'}),/连接中断/);
  await assert.rejects(requestJSON('slow',{timeoutMs:5}),/加载超时/);
  const controller = new AbortController();
  const reading = requestJSON('loading',{signal:controller.signal});
  controller.abort();
  await assert.rejects(reading,{name:'AbortError'});
  await assert.rejects(requestJSON('gone',{signal:controller.signal}),{name:'AbortError'});
  assert.equal(calls,6);
});

test('tab login does not silently change across identities or require persistent storage', async () => {
  const {sessionTokenStore} = await import('./http-client.js');
  const temporary = new Map();
  const legacy = new Map([['nbco_token','old']]);
  const storage = map => ({getItem:k=>map.get(k),setItem:(k,v)=>map.set(k,v),removeItem:k=>map.delete(k)});
  try {
    globalThis.sessionStorage = storage(temporary);
    globalThis.localStorage = storage(legacy);
    const first = sessionTokenStore();
    assert.equal(first.token,'old');
    first.token = 'verified';
    assert.equal(legacy.size,0);
    assert.equal(sessionTokenStore().token,'verified');
    legacy.set('nbco_token','different');
    assert.equal(first.token,'verified');
    first.token = '';
    assert.equal(sessionTokenStore().token,'');
  } finally {
    delete globalThis.sessionStorage;
    delete globalThis.localStorage;
  }
  const memory = sessionTokenStore();
  memory.token = 'temporary';
  assert.equal(memory.token,'temporary');
  assert.equal(sessionTokenStore().token,'');
});

test('manual form retries reuse the key only until a definitive response or changed input', async () => {
  const {formTool} = await import('./team.js');
  const keys = [];
  const send = formTool(async (name, args, key) => {
    keys.push(key);
    if (keys.length === 1 || keys.length === 3) throw Error('loss');
    if (keys.length === 4) return {status:'rejected', result:'无权限'};
    return {status:'succeeded',result:'done'};
  });
  const submit = name => send('invite_employee',{name});
  await assert.rejects(submit('A'), /loss/);
  await submit('A');
  await assert.rejects(submit('A'), /loss/);
  await assert.rejects(submit('B'), /无权限/);
  await submit('B');
  assert.equal(keys[0],keys[1]);
  assert.equal(new Set(keys).size,4);
});
