'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');

test('workstation setup only links published executables and their checksum files', async () => {
  const { workerDownloads } = await import('./team.js');
  assert.match(workerDownloads([], true), /docker-compose\.workers\.yml/);
  assert.doesNotMatch(workerDownloads(undefined, false), /docker-compose|href=/);
  const html = workerDownloads(['nbco-worker-windows-arm64.exe', 'nbco-worker-darwin-amd64', 'unknown/<bad>'], true);
  assert.match(html, /macOS · Intel/);
  const base = "/downloads/worker/nbco-worker-windows-arm64.exe";
  assert.ok(html.includes(`href="${base}?download=1"`));
  assert.ok(html.includes(`href="${base}.sha256?download=1"`));
  assert.equal(html.match(/href=/g)?.length, 4);
  assert.doesNotMatch(html, /bad|linux|Apple|https?:/);
});

test('binding lookup is explicit and rejects a different worker or malformed result', async () => {
  const { requestWorkerBinding } = await import('./team.js');
  const { signal } = new AbortController();
  const result = { code: 'wbc_' + 'a'.repeat(24), worker_id: 3, expires_at: '2028-10-01T12:00:00Z' };
  const received = await requestWorkerBinding(3, async (path, options) => {
    assert.equal(path, '/api/admin/workers/3/binding-code');
    assert.deepEqual(options, { method: 'POST', signal, quiet: true });
    return result;
  }, signal);
  assert.equal(received, result);
  await assert.rejects(requestWorkerBinding(4, async () => result, signal), /绑定信息不完整/);
  await assert.rejects(requestWorkerBinding(3, async () => ({ ...result, code: 'other' }), signal), /绑定信息不完整/);
  await assert.rejects(requestWorkerBinding('bad', () => assert.fail(), signal), /重新选择/);
});
