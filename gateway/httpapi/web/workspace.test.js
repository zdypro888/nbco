'use strict';

const assert = require('node:assert/strict');
const test = require('node:test');
const ui = {
  esc: value => String(value).replaceAll('&', '&amp;').replaceAll('"', '&quot;').replaceAll('<', '&lt;'),
  icon: () => '',
};

function replace(t, key, value) {
  const old = Object.getOwnPropertyDescriptor(globalThis, key);
  globalThis[key] = value;
  t.after(() => old ? Object.defineProperty(globalThis, key, old) : delete globalThis[key]);
}

test('workspace registry drops non-page data and distinguishes titles before applying personal order', async t => {
  const { pageList, rememberPage, orderedPages, shelf, normalizeWorkspacePage } = await import('./workspace.js');
  const saved = new Map();
  replace(t, 'sessionStorage', { getItem: k => saved.get(k), setItem: (k, v) => saved.set(k, v) });
  assert.equal(normalizeWorkspacePage('  a-b_4 '), 'a-b_4');
  for (const bad of ['a'.repeat(65), [], 5, 'a/b', 'x?q=1', 'a.b', '-xx', 'X']) assert.equal(normalizeWorkspacePage(bad), '');
  const pages = pageList([null, { name: 'a?', title: 'unsafe' }, { name: 'a', title: '报表', content: 'secret' },
    { name: 'b', title: '报表' }, { name: 'c', title: '"><img>' }]);
  assert.deepEqual(pages.slice(0, 2), [{ name: 'a', title: '报表 · 1' }, { name: 'b', title: '报表 · 2' }]);
  assert.deepEqual(orderedPages(pages, ['deleted', 'b']).map(p => p.name), ['b', 'a', 'c']);
  for (const slug of ['x', 'a', 'y', 'deleted', 'b', 'b', '../z']) rememberPage(1, slug);
  assert.deepEqual(JSON.parse(saved.get('nbco-pages:1')), ['b', 'deleted', 'y', 'a']);
  const render = id => shelf({ me: { id }, workspacePages: pages }, ui);
  assert.ok(render(1).indexOf('报表 · 2') < render(1).indexOf('报表 · 1'));
  assert.ok(render(2).indexOf('报表 · 2') > render(2).indexOf('报表 · 1'));
  assert.doesNotMatch(render(1), /<img|deleted|secret|unsafe/);
  assert.match(render(1), /&quot;>&lt;img>/);
});

test('current ticket and latest registry determine the shelf and new-page link, including account cancellation', async t => {
  const { refreshPages } = await import('./workspace.js');
  const owner = { controller: new AbortController(), me: { id: 9 } };
  const list = { isConnected: true }, note = {};
  replace(t, 'document', { querySelector: key => key === '[data-created-pages]' ? note : list });
  const reads = [];
  replace(t, 'fetch', (path, opts) => new Promise(resolve => reads.push({ path, opts, resolve })));
  const load = async (names, beforeTurn, savedPages) => {
    const pending = refreshPages(owner, () => 'personal-ticket', ui, beforeTurn, savedPages);
    await Promise.resolve();
    const { path, opts, resolve } = reads.shift();
    assert.equal(path, '/ui/api/pages');
    assert.deepEqual([...opts.headers.entries()], [['x-ihtml-user', 'personal-ticket']]);
    return async () => {
      resolve(Response.json({ pages: names.map(name => ({ name })) }));
      await pending;
    };
  };
  const stale = await load(['obsolete']);
  await (await load(['initial']))();
  await stale();
  assert.doesNotMatch(list.innerHTML, /obsolete/);
  assert.match(list.innerHTML, /workspace_page=initial/);
  const before = owner.workspacePages;
  // The in-flight directory read can already see the new page before the response arrives.
  await (await load(['initial', 'new_page']))();
  await (await load(['initial', 'new_page'], before))();
  assert.match(note.innerHTML, /workspace_page=new_page/);
  assert.doesNotMatch(note.innerHTML, /initial/);
  await (await load(['other', 'new_page'], owner.workspacePages, new Set(['new_page', 'hidden'])))();
  assert.match(note.innerHTML, /已更新.*workspace_page=new_page/);
  assert.doesNotMatch(note.innerHTML, /other|hidden/);
  await (await load(['new_page'], owner.workspacePages, new Set()))();
  assert.equal(note.innerHTML, '');
  await refreshPages(owner, () => { throw new Error('unavailable'); }, ui);
  assert.match(list.innerHTML, /retry-pages/);
  assert.doesNotMatch(list.innerHTML, /new_page/);
  const cancelled = await load(['late'], owner.workspacePages);
  owner.controller.abort();
  await cancelled();
  assert.deepEqual(owner.workspacePages.map(p => p.name), ['new_page']);
  assert.equal(note.innerHTML, '');
});

test('drafting never sends, replaces a pending draft, or interrupts a turn', async () => {
  const { goalRequest, startPageDraft } = await import('./workspace.js');
  assert.equal(goalRequest('chat', '  明天安排  '), '明天安排');
  assert.equal(goalRequest('page', '   '), '');
  assert.match(goalRequest('page', '周报'), /新建.*保留原有页面。.*\n周报/);
  const field = { value: '', setSelectionRange() {} }, note = {};
  const host = { id: 'ihtmlAssistant', querySelector: () => field };
  const chat = { busy: true, open() {}, getMessages: () => [{ role: 'user' }], draft: s => field.value = s };
  startPageDraft(host, chat, note);
  assert.equal(field.value, '');
  assert.match(note.textContent, /回复/);
  chat.busy = false;
  startPageDraft(host, chat, note);
  assert.match(field.value, /刚才的结果/);
  field.value = '保留';
  startPageDraft(host, chat, note);
  assert.equal(field.value, '保留');
  assert.match(note.textContent, /保留/);
});

test('assistant scope uses only visible authorized references, never the body or form fields', async () => {
  const { assistantScope } = await import('./workspace.js');
  const pages = [['tasks', '', '任务'], ['expenses', '', '费用']];
  const state = { route: 'tasks', selected: { kind: 'task', id: 9, title: 'private' } };
  assert.deepEqual(assistantScope(state, pages, true), { path: '/tasks', title: '任务 #9' });
  assert.deepEqual(assistantScope(state, pages, false), { path: '/tasks', title: '任务' });
  assert.equal(assistantScope(state, [], true), null);
  assert.equal(assistantScope({ ...state, search: { query: 'private' } }, pages, true), null);
  state.route = 'expenses';
  state.expenses = { month: '2026-12', team: true, note: 'private' };
  assert.deepEqual(assistantScope(state, pages, true), { path: '/expenses', title: '2026-12 · 团队费用' });
});

test('workspace theme follows reattached styles without changing the saved item or observing table rows', async t => {
  const { bindWorkspaceTheme } = await import('./workspace.js');
  const observed = [];
  let update, disconnected = false;
  replace(t, 'MutationObserver', class {
    constructor(fn) { update = fn; }
    observe(target, options) { observed.push([target, options]); }
    disconnect() { disconnected = true; }
  });
  const style = (backgroundColor, extra = {}) => ({
    backgroundColor, backgroundImage: 'initial', ...extra, writes: {},
    getPropertyValue(name) { return this[name.replace(/-(.)/g, (_, c) => c.toUpperCase())]; },
    getPropertyPriority: key => key === 'background-color' ? 'important' : '',
    setProperty(key, value, priority) { this.writes[key] = [value, priority]; },
  });
  const light = style('rgb(255, 255, 255)', { color: 'rgb(122, 135, 147)' });
  const header = style('rgb(246, 248, 250)', { position: 'sticky' });
  const card = style('white', { backgroundImage: 'none', borderBottomColor: 'rgb(230, 232, 235)' });
  const custom = [
    style('rgb(253, 232, 231)'), style('rgb(21, 49, 86)', { color: 'white' }),
    style('white', { backgroundImage: 'linear-gradient(red, blue)' }),
    style('var(--ui-surface)'), style('rgba(255, 255, 255, 0.5)'), style('white', { position: 'fixed' }),
  ];
  const sheet = (...styles) => ({ cssRules: [{ cssRules: styles.map(style => ({ selectorText: '.any', style })) }] });
  const node = { textContent: '.any{background:white}', sheet: sheet(light, header, ...custom) };
  const app = { hasAttribute: () => false, querySelectorAll: () => [] };
  const root = { querySelector: () => app, querySelectorAll: () => [node, { sheet: null }] };
  const stop = bindWorkspaceTheme({ querySelector: () => root });
  assert.deepEqual(observed, [[root, {childList: true}], [app, {childList: true}]]);
  assert.deepEqual(light.writes['background-color'], ['var(--nbco-fill, rgb(255, 255, 255))', 'important']);
  assert.equal(light.writes.color[0], 'var(--nbco-muted, rgb(122, 135, 147))');
  assert.match(header.writes['background-color'][0], /^var\(--nbco-sticky,/);
  for (const entry of custom) {
    assert.equal(entry.writes['background-color'], undefined);
    assert.equal(entry.writes.color, undefined);
    assert.equal(entry.writes['--nbco-muted'][0], 'initial');
  }
  light.writes = {};
  update();
  assert.deepEqual(light.writes, {});
  node.sheet = sheet(card);
  update();
  assert.match(card.writes['background-color'][0], /^var\(--nbco-fill,/);
  assert.match(card.writes['border-bottom-color'][0], /^var\(--nbco-rule,/);
  assert.equal(node.textContent, '.any{background:white}');
  stop();
  assert.ok(disconnected);
});
