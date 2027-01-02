'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

function functionSource(name) {
  const start = source.indexOf(`function ${name}(`);
  assert.ok(start >= 0, `missing ${name}`);
  const end = source.indexOf('\nfunction ', start + 1);
  return source.slice(start, end < 0 ? source.length : end);
}

function fixture(route) {
  const host = { textContent: '正在连接助手…' };
  const menu = {};
  const calls = [];
  const state = { route, me: { id: 42 }, workspacePage: 'home' };
  const context = vm.createContext({
    URL, state, ihtmlMountGeneration: 3, ihtmlWorkspace: null,
    ihtmlMountOwner: { chatOnly: false, userID: '' }, assistantDisplay: { userID: '', messages: [] },
    root: { dataset: { cspNonce: 'host-nonce' } },
    document: { querySelector: selector => selector === '#ihtmlWorkspaceMenu' ? menu : host },
    window: { location: { origin: 'https://nbco.test' }, ihtml: {
      mount: (el, opts) => { calls.push({ mode: 'workspace', el, opts }); return { destroy() { calls.push({ mode: 'destroy' }); } }; },
      mountChat: (el, opts) => { calls.push({ mode: 'chat', el, opts }); return {
        chat: { getMessages: () => [{ role: 'user', content: 'saved question' }, { role: 'assistant', content: 'saved answer' }] },
        destroy() { calls.push({ mode: 'destroy' }); },
      }; },
    } },
    getIHTMLTicket() {}, resetIHTMLAuth() {}, normalizeWorkspacePage: value => value,
    syncBrowserLocation() {}, addLog() {},
  });
  vm.runInContext(['renderChatRoute', 'disposeIHTMLWorkspace', 'mountIHTMLWorkspace'].map(functionSource).join('\n'), context);
  return { context, state, host, menu, calls };
}

test('assistant mounts shared chat-only UI with identity-scoped ticket auth', () => {
  const { context, calls, host } = fixture('chat');
  vm.runInContext('mountIHTMLWorkspace(3)', context);
  assert.equal(calls.length, 1);
  const call = calls[0];
  assert.equal(call.mode, 'chat');
  assert.equal(call.el, host);
  assert.equal(host.textContent, '');
  assert.equal(call.opts.strings.new_session, '清屏');
  assert.match(call.opts.strings.agent_deep_hint,/权限/);
  assert.ok(call.opts.starters.length);
  assert.equal(call.opts.base, 'https://nbco.test/ui/');
  assert.equal(call.opts.storageKey, 'nbco-assistant:42');
  assert.equal(call.opts.auth, context.getIHTMLTicket);
  assert.equal(call.opts.connectionAuth, context.getIHTMLTicket);
  assert.equal(call.opts.scriptNonce, 'host-nonce');
  assert.equal(call.opts.contextProvider().page.path, '/chat');
  assert.equal(call.opts.contextProvider().page.visible_text, '');
  const html = vm.runInContext('renderChatRoute()', context);
  assert.match(html, /id="ihtmlAssistant"/);
  assert.doesNotMatch(html, /chatInput|chatLog|data-form/);
  vm.runInContext('disposeIHTMLWorkspace(); mountIHTMLWorkspace(3)', context);
  assert.equal(calls.length, 2);
  assert.equal(calls[1].mode, 'destroy');
  vm.runInContext('mountIHTMLWorkspace(4)', context);
  assert.equal(calls[2].opts.initialMessages[1].content, 'saved answer');
  assert.ok(calls[2].opts.initialMessages[0].id);
  assert.notEqual(calls[2].opts.initialMessages[0].id,calls[2].opts.initialMessages[1].id);
});

test('assistant display snapshots never migrate to another user', () => {
  const { context, state, calls } = fixture('chat');
  vm.runInContext('mountIHTMLWorkspace(3); disposeIHTMLWorkspace()', context);
  state.me.id = 99;
  vm.runInContext('mountIHTMLWorkspace(4)', context);
  assert.equal(calls[2].opts.initialMessages, undefined);
  assert.equal(calls[2].opts.storageKey, 'nbco-assistant:99');
});

test('workspace and chat follow the light panel palette even over a dark wallpaper', () => {
  for (const route of ['workspace', 'chat']) {
    const { context, calls } = fixture(route);
    vm.runInContext('mountIHTMLWorkspace(3)', context);
    const { theme } = calls[0].opts;
    assert.equal(theme.mode, 'light');
    assert.equal(theme.text, 'var(--text)');
    assert.equal(theme.muted, 'var(--muted)');
    assert.equal(theme.bg, 'var(--bg)');
  }
});

test('workspace retains full mount and stale/other routes never mount', () => {
  const { context, calls, state, menu } = fixture('workspace');
  vm.runInContext('mountIHTMLWorkspace(2)', context);
  assert.equal(calls.length, 0);
  vm.runInContext('mountIHTMLWorkspace(3)', context);
  assert.equal(calls[0].mode, 'workspace');
  assert.equal(calls[0].opts.menu, menu);
  assert.equal(calls[0].opts.storageKey, 'nbco-dynamic-workspace:42');
  state.route = 'files';
  vm.runInContext('mountIHTMLWorkspace(3)', context);
  assert.equal(calls.length, 1);
});

test('review submits the displayed revision and refuses to guess a missing one', async () => {
  const { actionInput, taskDraft } = await import('./task-detail.js');
  const sent = [];
  const alert = {};
  const context = vm.createContext({
    state: { route: 'tasks', taskDrafts: new Map(), controller: new AbortController() },
    document: { querySelector: selector => selector === '#task-feedback' ? alert : null },
    invokeTool: async (name, args) => { sent.push({ name, ...args }); return { status: 'rejected', result: '版本已更新' }; },
    taskDraft, actionInput,
    loadRoute: () => assert.fail('rejections should keep the form open'),
  });
  vm.runInContext(source.slice(source.indexOf('async function runTaskAction('), source.indexOf('async function uploadFiles(')), context);
  const draft = taskDraft(context.state, 27, context.invokeTool);
  draft.values.reason = '改完再提交';
  await context.runTaskAction('accept-task', '27', '3');
  assert.equal(alert.textContent, '版本已更新');
  assert.equal(context.state.taskDrafts.get(27).values.reason, '改完再提交');
  await context.runTaskAction('reject-task', '27', '9');
  await context.runTaskAction('accept-task', '27', undefined);
  assert.match(alert.textContent, /缺少任务版本/);
  assert.deepEqual(sent, [
    {name: 'accept_task', task_id: 27, comment: '改完再提交', expected_revision: 3},
    {name: 'reject_task', task_id: 27, reason: '改完再提交', expected_revision: 9},
  ]);
});

test('the task board uses the server time and never marks submitted work overdue', async () => {
  const { taskTiming } = await import('./task-board.js');
  const asOf = '2026-12-28T14:00:00Z';
  const format = s => s || '';
  const task = { status: 'in_progress', deadline: '2026-12-28T13:05:00Z' };
  assert.deepEqual(taskTiming(task, asOf, format), {tone: 'late', text: '逾期 55 分钟'});
  assert.equal(taskTiming({...task, deadline:'2026-12-29T14:00:00Z'}, asOf, format).tone, 'soon');
  assert.equal(taskTiming({...task, deadline:'2026-12-29T14:00:01Z'}, asOf, format).tone, undefined);
  assert.equal(taskTiming({...task, deadline:null}, asOf, format).text, '未设截止时间');
  for (const status of ['done','accepted','cancelled','split']) {
    assert.equal(taskTiming({...task, status}, asOf, format).tone, undefined);
  }
});

test('changing filters ignores a slower earlier response and clears stale results on error', async () => {
  const {newTaskBoard, loadBoardPage} = await import('./task-board.js');
  const board = newTaskBoard();
  const slow = Promise.withResolvers();
  const first = loadBoardPage(board, false, () => slow.promise);
  Object.assign(board, {filter:'blocked', query:'A & B', role:'mine'});
  const page = {tasks: [{id:2}], counts: {blocked:1}};
  await loadBoardPage(board, false, async path => {
    const params = new URL(path, 'https://nbco.test').searchParams;
    assert.deepEqual(Object.fromEntries(params), {filter:'blocked',role:'mine',limit:'20',offset:'0',q:'A & B'});
    return page;
  });
  slow.resolve({tasks:[{id:1}]});
  assert.equal(await first, false);
  assert.equal(board.page, page);
  assert.equal(board.busy, false);
  await loadBoardPage(board, true, async () => { throw Error('暂时不可用'); });
  assert.equal(board.page, null);
  assert.equal(board.error, '暂时不可用');
});

test('removing the last task on a page returns to the nearest nonempty page', async () => {
  const {newTaskBoard, loadBoardPage} = await import('./task-board.js');
  const board = {...newTaskBoard(), offset:12, filter:'review'};
  const offsets = [];
  await loadBoardPage(board, true, async path => {
    const params = new URL(path, 'https://nbco.test').searchParams;
    offsets.push(Number(params.get('offset')));
    return { counts:{review:12}, tasks:offsets.length===1 ? [] : [{id:7}] };
  });
  assert.deepEqual(offsets,[12,6]);
  assert.equal(board.offset,6);
  assert.equal(board.page.tasks[0].id,7);
});

test('task board renders real state, escaped labels and counts for overlapping filters', async () => {
  const {newTaskBoard, renderTaskBoard} = await import('./task-board.js');
  const board = newTaskBoard();
  board.query = '名字 " & 名称';
  board.page = {
    tasks:[{ id:5, priority:'high', remaining_dependencies:1, title:'A < B', assignee_name:'示例', status:'awaiting_input'}],
    counts:{all:1,blocked:1,input:1,overdue:0,review:0,soon:0,history:0}, limit:20,
  };
  const { statusAppearance } = await import('./shell.js');
  const ui = vm.createContext({ statusAppearance, root: { dataset: { assets: '/assets/version/' } } });
  vm.runInContext(['esc','fmtTime','icon','statusPill'].map(functionSource).join('\n'),ui);
  const html = renderTaskBoard(board,false,{kind:'task',id:5},ui);
  assert.match(html,/\/assets\/version\/icons\.svg#/);
  assert.match(html,/全部在办 <b>1/);
  assert.match(html,/A &lt; B/);
  assert.match(html,/名字 &quot; &amp; 名称/);
  assert.match(html,/aria-pressed="true" aria-controls="inspector"/);
  assert.match(html,/1 项前置/);
  assert.doesNotMatch(html,/type="checkbox"|class="progress"/);
});

test('task actions retain validation context, reject invalid merges and deduplicate clicks', async () => {
  const request = Promise.withResolvers();
  const sent = [];
  const { taskDraft, actionInput } = await import('./task-detail.js');
  const alert = {};
  const panel = {disabled:false};
  const context = vm.createContext({
    state: {route:'tasks', taskDrafts:new Map(), controller:new AbortController()},
    taskDraft, actionInput, setResult(){}, addLog(){}, loadRoute(){},
    document: {
      querySelector: selector => ({'.task-actions':panel,'#task-feedback':alert})[selector],
    },
    invokeTool: async (name,args) => { sent.push({name,...args}); return request.promise; },
  });
  const draft = taskDraft(context.state,8,context.invokeTool);
  draft.values = { cancelReason:'内容重复', replacement:'自己' };
  vm.runInContext(source.slice(source.indexOf('async function runTaskAction('),source.indexOf('async function uploadFiles(')),context);
  await context.runTaskAction('cancel-task','8',4);
  assert.match(alert.textContent,/有效编号/);
  assert.equal(sent.length,0);
  draft.values.replacement = '10';
  const submit = context.runTaskAction('cancel-task','8',4);
  await context.runTaskAction('cancel-task','8',4);
  assert.equal(panel.disabled,true);
  assert.deepEqual(sent,[{name:'cancel_assigned_task',task_id:8,reason:'内容重复',superseded_by:10,expected_revision:4}]);
  request.resolve({status:'succeeded',result:'已合并'});
  await submit;
  assert.equal(panel.disabled,false);
  assert.match(context.state.boardMessage,/已合并/);
});

test('admin overview makes eight requests and loads action history only on demand', async () => {
  const {newTaskBoard, loadBoardPage} = await import('./task-board.js');
  const {watchSchedules} = await import('./schedules.js');
  const {readMaterials} = await import('./library.js');
  const state = {me:{is_superadmin:true}, route:'command', controller:new AbortController(),
    board:newTaskBoard(), logsOpen:false, logVersion:0};
  const requests = [];
  const ctx = vm.createContext({state, loadBoardPage, readMaterials, watchSchedules, renderLogsOnly() {}, api: async path => {
    requests.push(path);
    if (path.startsWith('/api/data/material_cases?')) return {offset:0, total:0, mine_total:0, file_links:0, rows:[]};
    return {tasks:[], current_model:'demo', turns:[{id:1}]};
  }});
  vm.runInContext(source.slice(source.indexOf('async function loadCommandData('),source.indexOf('async function runEvals(')),ctx);
  await ctx.loadCommandData();
  assert.equal(requests.length,8);
  assert.equal(requests.filter(path => path.startsWith('/api/data/material_cases?')).length,1);
  assert.equal(requests.filter(path => path.startsWith('/api/schedules?')).length,1);
  assert.equal(state.currentModel,'demo');
  assert.equal(requests.filter(x => x.includes('task-board')).length,1);
  assert.ok(requests.every(x=> !x.includes('ai-settings') && !x.includes('action-turns')));
  state.logsOpen = true;
  await ctx.loadActionLogs();
  assert.equal(requests.at(-1),'/api/admin/action-turns?scope=all');
  assert.equal(state.actionTurns[0].id,1);
});

test('action logs show observed iterations and compactions without inventing legacy counts', () => {
  const ctx = vm.createContext({});
  vm.runInContext(['truncate','actionLogMessage','actionToolEvidenceLabel'].map(functionSource).join('\n'),ctx);
  assert.doesNotMatch(ctx.actionLogMessage({}), /模型调用|上下文压缩/);
  const label = ctx.actionLogMessage({evidence:{turn_context:{model_calls:4,agent_iterations:3,context_compactions:1}}});
  assert.match(label,/模型调用 4 次 · 迭代 3 次 · 上下文压缩 1 次/);
});

test('model settings distinguish the running model, the catalog and actual tool access', async () => {
  const {privateRouteText} = await import('./model-check.js');
  const state = {
    me: {is_superadmin:true},
    ai: {current_model:'live<1>', private_chat_policy:'api_model_override', default_model:'standard', available_models:['option'], provider:'<provider>'},
    capabilities:[
      {domain_label:'任务', available:true}, {domain_label:'任务', available:false},
      {domain:'<files>', available:true},
    ],
  };
  const ctx = vm.createContext({ state, icon: () => '', modelReport: () => 'report', privateRouteText, fmtTime: String });
  vm.runInContext(['esc','modelOptions','renderModelRoute','modelForm','actionResult','capabilitySummary']
    .map(functionSource).join('\n'), ctx);
  const [current,settings] = ctx.renderModelRoute().split('<section class="surface model-settings">');
  assert.match(current, /live&lt;1/);
  assert.match(current, /test-model/);
  assert.match(current, /当前模型使用 API/);
  assert.match(current, /无法验证 Codex 登录/);
  assert.doesNotMatch(current, /<provider>|apply-model|modelSelect/);
  assert.match(settings, /modelSelect/);
  assert.match(settings, /apply-model/);
  assert.doesNotMatch(settings, /test-model/);
  const summary = ctx.capabilitySummary();
  assert.match(summary, /max="3" value="2"/);
  assert.match(summary, /任务<\/td><td>1<\/td><td>2/);
  assert.doesNotMatch(summary, /<files>/);
  state.capabilities = [];
  assert.doesNotMatch(ctx.capabilitySummary(), /meter/);
  state.me.is_superadmin = false;
  assert.doesNotMatch(ctx.renderModelRoute(), /live|test-model|modelSelect/);
});

test('model filter preserves a hidden or offline selection and a partial save never resets it', async () => {
  const ai = {available_models:['llm-one','llm-two'], default_model:'llm-default', runtime_model:'old-name',stream_reasoning:true};
  const state = {me:{is_superadmin:true},route:'model',ai};
  const sent = [];
  const button = {disabled:false};
  const ctx = vm.createContext({
    state, document: {querySelector:s=>({'#modelSelect':{value:'old-name'},'#streamReasoning':{checked:false}}[s] || button)},
    api:async (_,opts)=>{sent.push(JSON.parse(opts.body));return {...ai,current_model:'old-name',stream_reasoning:false};},
    setResult(){}, renderApp(){}, addLog(){},
  });
  vm.runInContext(['esc','modelOptions'].map(functionSource).join('\n')+'\n'+
    source.slice(source.indexOf('async function applyModel('),source.indexOf('function routeFromAction(')),ctx);
  const list = ctx.modelOptions(ai,'old-name','Two');
  assert.match(list.html, /option selected value="old-name"/);
  assert.match(list.html,/llm-two/);
  assert.doesNotMatch(list.html,/llm-one/);
  assert.equal(list.count,'匹配 1 / 2');
  assert.match(ctx.modelOptions(ai,'llm-two','one').html,/option selected value="llm-two"/);
  await ctx.applyModel();
  assert.deepEqual(sent,[{stream_reasoning:false}]);
  assert.equal(button.disabled,false);
});

test('workflow buttons ignore duplicate clicks, preserve rejections and refresh the current route', async () => {
  const requests = [];
  const refresh = [];
  const result = [];
  const state = {me:{id:1,is_superadmin:true},route:'command',workers:[{owner_id:1,status:'active'}],
    workflowRetries:new Map(), selectedFiles:new Map([[21,{id:21}]])};
  const button = {disabled:false};
  const confirm = {checked:false};
  const ctx = vm.createContext({
    state, canStartWorkflow:()=>true, selectedFileList:()=>Array.from(state.selectedFiles.keys()), newRequestID:()=>'test42',
    document: {querySelector:s=>({
      '#inspector [data-action^="start-"]':button,
      '#materialInstruction':{value:'test'}, '#upgradeConfirm':confirm,
    })[s]},
    setResult:(msg,ok=true)=>result.push([msg,ok]),addLog(){},
    api:async (_,opts)=>{
      const body = JSON.parse(opts.body);
      requests.push(body.name);
      if(body.name==='material_intake') assert.deepEqual(body.args.file_ids,[21]);
      return body.name==='material_intake' ? {status:'accepted',result:'created',data:{task_id:87}} : {status:'rejected',result:'declined'};
    },
    loadRoute:async r=>refresh.push(r),
  });
  vm.runInContext(source.slice(source.indexOf('function workflowFeedback('),source.indexOf('async function applyModel(')),ctx);
  await Promise.all([ctx.startMaterial(),ctx.startMaterial()]);
  assert.deepEqual(refresh,['tasks']);
  assert.equal(state.selectedFiles.size,0);
  assert.equal(state.boardMessage,'created');
  await ctx.startUpgrade();
  assert.equal(requests.length,1);
  confirm.checked = true;
  await ctx.startUpgrade();
  assert.deepEqual(requests,['material_intake','nbco_upgrade']);
  assert.deepEqual(result.at(-1),['declined',false]);
  assert.equal(refresh.length,1);
  assert.equal(button.disabled,false);
});

test('only the original chat mounts pending previews, never a new user or a workspace', () => {
  for (const [route,user,expected] of [['chat','42',true],['chat','41',false],['workspace','42',false]]) {
    const {context,calls}=fixture(route);
    const operations=[{id:'waiting',proposalRecorded:true,status:'pending'}];
    context.assistantDisplay={userID:user,messages:[{id:'q',role:'user',content:'待核对'}],operations};
    vm.runInContext('mountIHTMLWorkspace(3)',context);
    const {opts}=calls[0];
    assert.equal(opts.initialOperations,expected ? operations : undefined);
    assert.equal(opts.params?.nbco_preview,expected ? '1' : undefined);
    assert.equal(opts.initialMessages?.[0].id,expected ? 'q' : undefined);
  }
});

test('chat jobs navigate to the current task and dispatch only for the captured user', async () => {
  const { context, state, calls } = fixture('chat');
  const { sendDispatch } = await import('./task-board.js');
  const requests = [], navigation = [];
  Object.assign(context, {
    sendDispatch,
    api(path, opts) { requests.push([path, opts]); return Promise.resolve({items: []}); },
    loadRoute(route, opts) { navigation.push([route, opts.taskID]); },
  });
  vm.runInContext('mountIHTMLWorkspace(3)', context);
  const { tasks } = calls[0].opts;
  assert.equal(requests.length, 0, 'closed panel must not poll');
  const { signal } = new AbortController();
  await tasks.list({ cursor:'20', signal });
  assert.equal(requests[0][0], '/api/task-board?view=jobs&limit=10&offset=20');
  assert.equal(requests[0][1].signal, signal);
  assert.equal(requests[0][1].quiet, true);
  await tasks.open({ id:'9', version:'77', intent:'review', signal });
  assert.deepEqual(navigation, [['tasks', 9]]);
  assert.equal(requests.length, 1);
  context.ihtmlWorkspace.chat.busy = true;
  assert.throws(() => tasks.open({ id:'9', signal }), /暂时/);
  assert.equal(navigation.length, 1);
  context.ihtmlWorkspace.chat.busy = false;
  await tasks.control({ id:'9', action:'pause', version:'77', signal });
  assert.equal(requests[1][0], '/api/tasks/9/dispatch');
  assert.equal(requests[1][1].signal, signal);
  assert.deepEqual(JSON.parse(requests[1][1].body), { action:'pause', version:'77' });
  state.me.id = 99;
  assert.throws(() => tasks.control({ id:'9', version:'78', action:'resume', signal }), /切换/);
  assert.equal(requests.length, 2);
  const workspace = fixture('workspace');
  vm.runInContext('mountIHTMLWorkspace(3)', workspace.context);
  assert.equal(workspace.calls[0].opts.tasks, undefined);
});

test('a lost dispatch receipt rereads once, preserving edits and never resending', async () => {
  const task = {id: 9, revision: 2, execution: {id: 8, dispatch_version: 'v', dispatch_actions: ['pause']}};
  const page = {tasks: [task]};
  const board = {page, version: 1};
  const draft = {values: {reason: '验收意见尚未完成'}};
  const state = {board, selected: {kind: 'task', id: '9'}, controller: new AbortController(), taskDrafts: new Map([[9, draft]])};
  const feedback = {append() {}};
  const zone = {isConnected: true, querySelectorAll: () => [button], innerHTML: ''};
  const button = {dataset: {id: '9', version: 'v', control: 'pause'}, closest: () => zone};
  let reads = 0, sends = 0, nextPage = page;
  const context = vm.createContext({
    state, api() {}, dispatchHTML: t => t.execution.dispatch_actions[0], esc: String,
    document: {querySelector: () => feedback, createElement: () => ({dataset: {}})},
    sendDispatch: async () => { sends++; throw new Error('回执丢失'); },
    loadBoardPage: async fresh => { reads++; fresh.page = nextPage; },
    renderLiveBoard() {},
    newTaskBoard: () => ({}), syncWorkerQueue() {},
    refreshTaskDetail: (_, after) => { zone.innerHTML = after.execution.dispatch_actions[0]; },
  });
  vm.runInContext(functionSource('visibleTask') + '\n' +
    source.slice(source.indexOf('async function adjustDispatch('), source.indexOf('async function runTaskAction(')), context);
  await context.adjustDispatch(button);
  assert.equal(zone.innerHTML, 'pause'); // explicitly re-enabled after confirmed read
  assert.equal(feedback.textContent, '回执丢失');
  button.disabled = false;
  zone.innerHTML = '';
  nextPage = null;
  await context.adjustDispatch(button);
  assert.equal(zone.innerHTML, '');
  assert.equal(button.disabled, true);
  assert.match(feedback.textContent, /暂时无法确认/);
  assert.equal(state.board.page, page);
  // A related task need not be on the board under the current filter.
  state.relatedTask = task;
  state.board.page = {tasks: []};
  button.disabled = false;
  nextPage = {tasks: [{...task, execution: {id: 8, dispatch_version: 'v2', dispatch_actions: ['resume']}}]};
  await context.adjustDispatch(button);
  assert.equal(zone.innerHTML, 'resume');
  assert.equal(state.board.page.tasks.length, 0);
  assert.equal(state.relatedTask.execution.dispatch_version, 'v2');
  assert.equal(state.taskDrafts.get(9), draft);
  assert.deepEqual([reads, sends], [3, 3]);
});

test('resume clears omitted pause flags in both queue and inspector without overwriting newer data', () => {
  const held = {id: 12, status: 'queued', dispatch_paused: true, updated_at: '2026-12-28T01:00:00Z'};
  const fresh = {id: 12, status: 'queued', updated_at: '2026-12-28T01:01:00Z'};
  const state = {workerRuns: [held]};
  const badge = {};
  const context = vm.createContext({state, fmtAge: String, esc: String, statusPill: String,
    document: {querySelector: () => ({querySelector: () => badge})}});
  vm.runInContext(functionSource('syncWorkerQueue'), context);
  context.syncWorkerQueue([{execution: fresh}, {execution: held}]);
  assert.equal(state.workerRuns[0].dispatch_paused, undefined);
  assert.match(badge.innerHTML, /^queued/);
});

test('worker badges warn on outages, incompatible clients or waiting work, and count only enabled accounts', async () => {
  const { workerSummary } = await import('./model-check.js');
  const state = { workers: [
    { status:'disabled', online:true }, { last_seen:null }, { online:true },
    { recently_active:true, last_seen:'2020-02-03' }, { recently_active:false, last_seen:'2020-02-03' }
  ] };
  const ctx = vm.createContext({ state, workerSummary });
  vm.runInContext(['workerCount','workerStatus'].map(functionSource).join('\n'), ctx);
  assert.equal(ctx.workerCount(), 'AI 员工 —');
  state.workersLoaded = true;
  assert.equal(ctx.workerCount(), 'AI 员工 2/4');
  const badges = state.workers.map(ctx.workerStatus);
  assert.match(badges[0], /class="pill">已停用/);
  assert.match(badges[1], /class="pill">待接入/);
  assert.match(badges[2], /green">在线/);
  assert.match(badges[3], /green">最近活跃/);
  assert.match(badges[4], /amber">离线/);
  assert.match(ctx.workerStatus({ online:true, requires_upgrade:true }), /amber/);
  for (const key of ['queued','retrying','claimed']) {
    assert.match(ctx.workerStatus({ activity:{ [key]:1 } }), /amber">待接入/);
  }
  assert.doesNotMatch(ctx.workerStatus({activity:{paused:2, awaiting_input:1}}), /amber/);
});

test('operations show failed layers separately and explain shared deliveries without counting skips as incidents', () => {
  const health = { delivery_failures_24h:4, notification_failures_24h:4, telegram_delivery_failures_24h:4,
    telegram_blocked_recipients_24h:2, telegram_blocked_notifications_24h:4, telegram_skipped_reminders_24h:1 };
  const ctx = vm.createContext({ state:{ops:{product_health:health}}, esc:String });
  vm.runInContext(['productExceptionRows','deliveryHealthNote','renderProductExceptions'].map(functionSource).join('\n'), ctx);
  const rows = ctx.productExceptionRows();
  assert.equal(rows.length, 3);
  const html = ctx.renderProductExceptions(rows);
  assert.match(html, /4 次通知.*屏蔽.*2 位接收人.*跳过 1 次.*不能将三项相加/);
  assert.equal((html.match(/pill red/g) || []).length, 3);
  assert.equal(ctx.deliveryHealthNote({notification_failures_24h:1}), '');
  ctx.state.ops.product_health = { telegram_skipped_reminders_24h:4 };
  assert.equal(ctx.productExceptionRows().length, 0);
  assert.equal(ctx.deliveryHealthNote(), '');
});

test('disabled Worker detail offers no binding actions and first contact is not counted as live', async () => {
  const { workerSummary, workerDiagnostics } = await import('./model-check.js');
  const pending = {id:1, status:'active', bound:false};
  const bound = {id:2, status:'active', bound:true, binding_expires_at:'2027-01-01'};
  const retired = {...bound, id:3, status:'disabled'};
  const state = { workersLoaded:true, workers:[pending, bound, retired] };
  const ctx = vm.createContext({state, workerSummary, workerDiagnostics, fmtTime:value => value || '', esc:String, canUseTool:() => true});
  vm.runInContext(['workerCount','workerStatus','workerInspector'].map(functionSource).join('\n'), ctx);
  assert.equal(ctx.workerCount(), 'AI 员工 0/2');
  assert.match(ctx.workerInspector(pending), /待绑定.*去对话补发绑定码/s);
  assert.match(ctx.workerInspector(bound), /待连接.*service-status.*查看绑定码/s);
  assert.doesNotMatch(ctx.workerInspector(retired), /绑定码|draft-worker|service-status/);
});

test("capability search supports Chinese names, effects and permission scope", () => {
  const state = { capabilities: [
    { name: "browser_action", title: "操作公开网页", description: "<external>", domain_label: "公开信息检索", effect: "execute", required_action: "manage_worker", approval_required: true, group_allowed: false },
    { name: "fetch_url", title: "读取网页", description: "读取文字", domain_label: "公开信息检索", effect: "read" },
  ] };
  const ctx = vm.createContext({ state, esc: x => String(x).replaceAll("<", "&lt;"), fmtTime: () => "", truncate: x => x });
  vm.runInContext(functionSource("renderCapabilityRows"), ctx);
  const result = ctx.renderCapabilityRows("网页 MANAGE_Worker");
  for (const line of ["browser_action", "操作公开网页", "需确认", "群聊禁用", "公开信息检索", "&lt;external>"]) assert.ok(result.includes(line),line);
  assert.doesNotMatch(result, /fetch_url|<external>/);
  assert.match(ctx.renderCapabilityRows("只读"), /fetch_url/);
  assert.match(ctx.renderCapabilityRows("缺少的工具"), /没有匹配/);
});

test('home submissions send once, keep ordinary drafts manual, and never overtake a pending review', async () => {
  for (const mode of ['send', 'manual', 'approval', 'different', 'stale', 'editing', 'not-ready']) {
    const { context, host, state } = fixture('chat');
    const sent = [], drafts = [];
    const question = '帮我整理本周交付';
    state.chatDraft = question;
    if (mode === 'approval') context.assistantDisplay = { userID: '42', operations: [{ id: 'waiting' }] };
    host.querySelector = () => mode === 'editing' ? { value: '正在写' } : null;
    const ready = Promise.withResolvers();
    context.window.ihtml.mountChat = () => ({
      ready: () => ready.promise,
      chat: {
        draft(text) { drafts.push(text); return mode !== 'not-ready'; },
        async send() { sent.push(drafts.at(-1)); return true; },
      },
    });
    context.mountIHTMLWorkspace(3, mode === 'manual' ? undefined : mode === 'different' ? '别的问题' : question);
    if (mode === 'stale') context.ihtmlMountGeneration++;
    ready.resolve();
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(sent, mode === 'send' ? [question] : [], mode);
    assert.deepEqual(drafts, ['editing', 'stale'].includes(mode) ? [] : [question], mode);
    assert.equal(state.chatDraft, ['editing', 'stale', 'not-ready'].includes(mode) ? question : '', mode);
  }
});

test('a failed history read or a remount can only deliver a draft to the assistant', async () => {
  for (const mode of ['restored', 'offline', 'retry', 'switch']) {
    const { context, host } = fixture('chat');
    const mounts = [];
    const retry = {};
    let loads = 0;
    Object.assign(host, { replaceChildren() {}, querySelector: () => retry });
    Object.assign(context, {
      queueMicrotask,
      async api() { if (mode === 'offline') throw new Error('offline'); return {}; },
      historyMessages: () => [],
      async loadWorkspaceAssets() { if (++loads === 1 && mode === 'retry') throw new Error('network'); },
      mountIHTMLWorkspace: (gen, question) => mounts.push(question),
    });
    vm.runInContext(functionSource('scheduleIHTMLWorkspaceMount'), context);
    context.scheduleIHTMLWorkspaceMount('明确提交');
    if (mode === 'switch') context.ihtmlMountGeneration++;
    await new Promise(resolve => setImmediate(resolve));
    if (mode === 'retry') {
      assert.equal(mounts.length, 0);
      retry.onclick();
      await new Promise(resolve => setImmediate(resolve));
    }
    assert.deepEqual(mounts, mode === 'switch' ? [] : [mode === 'restored' ? '明确提交' : undefined], mode);
  }
});

test('Telegram insets and the changing viewport share the root content height calculation', () => {
  const css = new Map();
  const context = vm.createContext({
    tg: { viewportHeight: 810, viewportStableHeight: 844, safeAreaInset: { top: 23, bottom: 14 }, contentSafeAreaInset: { top: 33 } },
    window: { innerHeight: 844, visualViewport: { height: 818 } },
    document: { documentElement: { style: { setProperty: (k, v) => css.set(k, v) } } },
  });
  vm.runInContext(source.slice(source.indexOf('function finitePixels('), source.indexOf('\nsyncViewportMetrics();')), context);
  context.syncViewportMetrics();
  assert.equal(css.get('--app-safe-top'), '33px');
  assert.equal(css.get('--app-safe-bottom'), '14px');
  assert.equal(css.get('--app-viewport-height'), '810px');
  context.tg.viewportHeight = 518;
  context.tg.contentSafeAreaInset = {};
  context.syncViewportMetrics();
  assert.equal(css.get('--app-safe-top'), '23px');
  assert.equal(css.get('--app-viewport-height'), '518px');
  assert.equal(css.get('--app-stable-viewport-height'), '844px');
});

test('a reminder leaving the home list closes its detail dialog and cannot reopen it empty', () => {
  let closed = 0;
  let empty = false;
  const inspector = {
    closest: selector => selector === '.inspector-dialog[open]' && { close() { closed++; } },
    replaceChildren() { empty = true; },
    hasChildNodes() { return !empty; },
  };
  const context = vm.createContext({
    state: { route: 'command' }, selectedItem: () => null,
    document: { querySelector: selector => selector === '#inspector' && inspector },
  });
  const reveal = source.slice(source.indexOf('function revealInspector('), source.indexOf('async function selectRow('));
  vm.runInContext(functionSource('renderInspector') + '\n' + reveal, context);
  context.renderInspector();
  assert.equal(closed, 1);
  assert.ok(empty);
  context.revealInspector();
  assert.equal(inspector.scrollTop, undefined);
});

test('inline assistant restores only the same visible record, without resubmitting it', async () => {
  const { context, state, host } = fixture('tasks');
  const field = { value: '' };
  const panel = { querySelector: () => host };
  const options = [], sent = [];
  state.assistantPanel = panel;
  state.assistantDrafts = new Map();
  state.chatScope = { path: '/tasks', title: '任务 #1' };
  host.querySelector = () => field;
  context.window.ihtml.mountChat = (_, opts) => {
    options.push(opts);
    return { ready: async () => {}, destroy() {}, chat: {
      draft: value => field.value = value, getMessages: () => [], send: () => sent.push(field.value),
    } };
  };
  context.mountIHTMLWorkspace(3);
  assert.equal(options[0].contextProvider().page.title, '任务 #1');
  assert.equal(options[0].contextProvider().page.visible_text, '');
  field.value = '这项工作还需要什么材料？';
  state.chatScope = null;
  assert.equal(options[0].contextProvider().page.path, '/chat');
  context.disposeIHTMLWorkspace();
  state.chatScope = { path: '/tasks', title: '任务 #2' };
  field.value = '';
  context.mountIHTMLWorkspace(4);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(field.value, '');
  context.disposeIHTMLWorkspace();
  state.chatScope.title = '任务 #1';
  context.mountIHTMLWorkspace(5, '这项工作还需要什么材料？');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(field.value, '这项工作还需要什么材料？');
  assert.deepEqual(sent, []);
  state.assistantPanel = null;
  await assert.rejects(async () => options[2].tasks.list({}), /会话已切换/);
});

test('page discovery compares with the registry at send time and omits browser details after unlinking', async () => {
  const { context, state, calls } = fixture('chat');
  const previous = [{ name: 'original' }], updates = [];
  state.workspacePages = previous;
  Object.assign(context, { icon() {}, esc() {}, refreshPages: (owner, ticket, ui, before, saved) => updates.push([before, [...saved]]) });
  context.mountIHTMLWorkspace(3);
  const { contextProvider, onChatEvent } = calls[0].opts;
  assert.equal(contextProvider().page.title, 'AI 助手');
  state.workspacePages = [...previous, { name: 'new' }];
  const event = { type: 'tool_result', tool_name: 'ui_publish_page', tool_status: 'success' };
  await onChatEvent({ ...event, tool_result: { workspace_pages: ['original'] } });
  await onChatEvent({ ...event, tool_status: 'error', tool_result: { workspace_pages: ['unpublished'] } });
  await onChatEvent({ type: 'assistant_done', continuation_pending: true });
  await onChatEvent({ type: 'assistant_done', background_replay: true });
  await onChatEvent({ type: 'assistant_done' });
  assert.deepEqual(updates, [[previous, ['original']]]);
});
