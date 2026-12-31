'use strict';

const assert = require('node:assert/strict');
const test = require('node:test');
const esc = value => String(value ?? '').replaceAll('&', '&amp;').replaceAll('"', '&quot;').replaceAll('<', '&lt;');
const ui = { esc, icon: key => `<i>${key}</i>`, brand: '示例 & 公司', mark: '示', workers: '0/1',
  indicator: { color: 'green', label: '控制台在线' }, unread: '', model: 'test-model' };

test('mobile and desktop expose the same authorized pages and account controls', async () => {
  const { pagesFor, renderShell, morePages, shortcuts } = await import('./shell.js');
  for (const [admin, workflows] of [[false, false], [false, true], [true, false]]) {
    const pages = pagesFor(admin, workflows);
    const state = { route: 'command', me: { name: '<name>', is_superadmin: admin }, logsOpen: false };
    const html = renderShell(state, pages, { ...ui, canCreate: admin });
    const more = morePages(state, pages, ui);
    const mobile = html.split('class="mobile-nav"')[1].split('</nav>')[0];
    const desktop = html.split('id="main-nav"')[1].split('</nav>')[0];
    const routes = text => Array.from(text.matchAll(/data-route="(\w+)"/g), match => match[1]);
    assert.deepEqual(routes(mobile), ['command', 'tasks', 'chat', 'workspace']);
    assert.ok(routes(more).includes('expenses'));
    assert.ok(routes(more).includes('files'));
    assert.ok(!pagesFor(admin, workflows, true).some(p => p[0] === 'expenses'));
    assert.deepEqual(routes(desktop), [...routes(mobile), ...routes(more)]);
    assert.equal(html.includes('data-route="workers"'), admin || workflows);
    assert.equal(html.includes('data-action="compose-task"'), admin);
    assert.equal(html.includes('test-model'), admin);
    for (const route of ['learning', 'model', 'ops']) assert.equal(routes(more).includes(route), admin);
    for (const space of [html, more]) {
      assert.match(space, /data-action="logout"/);
      assert.match(space, /data-action="toggle-logs"/);
      assert.doesNotMatch(space, /<name>/);
    }
    assert.equal(shortcuts(admin, ui.icon).includes('invite-member'), admin);
  }
});

test('home uses local time, escapes names and keeps drafts out of links', async () => {
  const { greeting, avatar, agenda } = await import('./shell.js');
  const now = new Date(2026, 11, 30, 9, 10);
  const banner = greeting('<林>', '"><img src=x>', ui, now);
  assert.match(banner, /早上好，&lt;林/);
  assert.match(banner, /12月30日/);
  assert.match(banner, /<textarea [^>]*>&quot;>&lt;img/);
  assert.match(banner, /data-mode="page"/);
  assert.match(banner, /data-mode="chat"/);
  assert.doesNotMatch(banner, /<img|href=|action=/);
  assert.match(avatar('🌏 A', esc), /🌏/);
  assert.match(greeting('陈', '', ui, new Date(2026, 11, 30, 21)), /晚上好/);
  assert.match(agenda([], false, ui), /data-action="create-schedule"/);
  const reminders = agenda([{id: 21, fire_at: '12:35'}], true,
    { ...ui, fmtTime: String, scheduleTitle: () => '<提醒>' });
  assert.match(reminders, /1\+/);
  assert.match(reminders, /data-select-kind="schedule" data-id="21"/);
  assert.match(reminders, /&lt;提醒>/);
  assert.match(reminders, /12:35/);
});

test('compact board preserves actionable filters and the complete board includes history', async () => {
  const { newTaskBoard, renderTaskBoard } = await import('./task-board.js');
  const board = { ...newTaskBoard(), page: { counts: {all: 3, review: 2, input: 1, history: 5}, tasks: [] } };
  const template = { ...ui, fmtTime: () => '', canCreate: true };
  const compact = renderTaskBoard(board, true, null, template);
  assert.match(compact, /data-board-filter="input"/);
  assert.match(compact, /data-route="tasks"/);
  assert.doesNotMatch(compact, /data-action="compose-task"|data-board-filter="history"/);
  const full = renderTaskBoard(board, false, null, template);
  assert.match(full, /data-board-filter="history"/);
  assert.match(full, /data-action="compose-task"/);
  assert.doesNotMatch(compact, /data-more-filters/);
  assert.match(full, /data-more-filters/);
  assert.match(full, /<option value="history".*历史 · 5/);
  assert.doesNotMatch(full, /逾期 <b>0/);
  board.filter = 'blocked';
  assert.match(renderTaskBoard(board, false, null, template), /<option value="blocked" selected>/);
  assert.match(renderTaskBoard(board, true, null, template), /data-board-filter="blocked" aria-pressed="true"/);
});

test('delegated controls ignore embedded UI without suppressing SDK handlers', async t => {
  const { onShellEvent } = await import('./shell.js');
  let listener, hits = 0;
  const previous = globalThis.document;
  t.after(() => previous ? globalThis.document = previous : delete globalThis.document);
  globalThis.document = { addEventListener(type, fn, capture) {
    assert.equal(type, 'click');
    assert.equal(capture, false);
    listener = fn;
  } };
  onShellEvent('click', () => hits++);
  for (const root of ['#ihtmlWorkspace', '#ihtmlAssistant', '#own-panel']) {
    listener({ target: { closest: selector => selector.includes(root) ? {} : null } });
  }
  assert.equal(hits, 1);
});

test('the appearance switch persists a device flag and tolerates blocked storage', async t => {
  const { pagesFor, renderShell, restoreAppearance, setAppearance } = await import('./shell.js');
  const saved = new Map();
  const storage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
  t.after(() => {
    if (storage) Object.defineProperty(globalThis, 'localStorage', storage);
    else delete globalThis.localStorage;
  });
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: k => saved.get(k), setItem: (k, v) => saved.set(k, v), removeItem: k => saved.delete(k) },
  });
  const html = { toggleAttribute(key, on) { this[key] = on; } };
  const shell = () => renderShell({ route: 'command', me: { name: 'demo' } }, pagesFor(false, false),
    { ...ui, solid: html['data-solid'], prism: html['data-prism'] });
  restoreAppearance(html);
  assert.doesNotMatch(shell(), /data-solid-toggle checked/);
  setAppearance(html, 'data-solid', true);
  assert.deepEqual([...saved], [['nbco_reduce_transparency', '1']]);
  delete html['data-solid'];
  restoreAppearance(html);
  assert.match(shell(), /data-solid-toggle checked/);
  setAppearance(html, 'data-solid', false);
  assert.equal(saved.size, 0);
  assert.match(shell(), /value="lake" checked/);
  setAppearance(html, 'data-prism', true);
  setAppearance(html, 'data-solid', true);
  const refreshed = { toggleAttribute: html.toggleAttribute };
  restoreAppearance(refreshed);
  assert.equal(refreshed['data-solid'], true);
  assert.equal(refreshed['data-prism'], true);
  setAppearance(html, 'data-solid', false);
  assert.match(shell(), /value="prism" checked/);
  assert.deepEqual([...saved], [['nbco_prism', '1']]);
  setAppearance(html, 'onclick', true);
  assert.equal(html.onclick, undefined);
  Object.defineProperty(globalThis, 'localStorage', { get() { throw Error('blocked'); } });
  restoreAppearance(html);
  setAppearance(html, 'data-prism', false);
  assert.match(shell(), /value="lake" checked/);
  setAppearance(html, 'data-solid', true);
  assert.match(shell(), /data-solid-toggle checked/);
  setAppearance(html, 'data-solid', false);
  assert.doesNotMatch(shell(), /data-solid-toggle checked/);
});
