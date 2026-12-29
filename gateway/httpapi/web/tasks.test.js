'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

test('assignment uses explicit owners, a local deadline and one role per participant', async () => {
  const { assignmentInput } = await import('./task-compose.js');
  const fields = new Map([
    ['title', ' 交付 '], ['description', '  '], ['assignee', '17'], ['project','5'], ['deadline','2026-12-30T11:35'],
    ['person-17', 'collaborator_ids'], ['person-25','reviewer_ids'], ['person-29','watcher_ids'], ['person-30',''],
    ['acceptance',' 原图 '],
  ]);
  const { args } = assignmentInput(fields);
  assert.deepEqual(args, {
    project_id:5, assignee_id:17, title:'交付', description:'交付', acceptance:'原图', priority:'normal',
    reviewer_ids:[25],watcher_ids:[29], deadline:new Date(2026,11,30,11,35).toISOString(),
  });
  fields.set('assignee','auto');
  assert.equal(assignmentInput(fields).args.assignee_id, undefined);
  fields.set('deadline','invalid');
  assert.throws(() => assignmentInput(fields), /截止/);
  fields.set('title',' ');
  assert.throws(() => assignmentInput(fields), /标题/);
});

test('project is created once if assignment has to be retried or the form is closed', async () => {
  const { submitAssignment } = await import('./task-compose.js');
  const values = new Map([['project','new'],['projectName','改版'],['title','设计'],['assignee','2']]);
  const controller = new AbortController();
  const calls = [];
  const send = async (name, args) => {
    calls.push(name);
    if (name === 'create_project') return {data:{project_id:6}};
    assert.equal(args.project_id,6);
    if (calls.length===2) throw Error('人员已停用');
    return {data:{task_id:10, created:false}, result:'已合并'};
  };
  const projectReady = id => values.set('project',String(id));
  await assert.rejects(submitAssignment(values,send,projectReady,controller.signal), /停用/);
  assert.equal(values.get('project'),'6');
  values.set('assignee','1');
  const task = await submitAssignment(values,send,projectReady,controller.signal);
  assert.deepEqual(task,{id:10, created:false, result:'已合并'});
  assert.deepEqual(calls,['create_project','assign_task','assign_task']);
  values.set('project','new');
  await assert.rejects(submitAssignment(values,async () => {
    controller.abort();
    return {data:{project_id:8}};
  }, () => assert.fail(),controller.signal), {name:'AbortError'});
});

test('execution belongs to contributors, review and observation stay separate', async () => {
  const { taskRights, taskActionsHTML } = await import('./task-detail.js');
  const task = {status:'pending',assigner_id:1,assignee_id:2,participants:[
    {user_id:3,role:'collaborator'}, {user_id:4,role:'watcher'}, {user_id:5,role:'reviewer'},
  ]};
  assert.equal(taskRights(task,{id:1,is_superadmin:true}).contribute,false);
  assert.equal(taskRights(task,{id:3}).start,true);
  assert.equal(taskRights(task,{id:2}).deliver,true);
  assert.equal(taskRights(task,{id:5}).review,false);
  assert.equal(taskActionsHTML(task,{id:4},{},{}),'');
  const waiting = taskRights({...task,status:'awaiting_input'}, {id:1});
  assert.equal(waiting.supplement,true);
  assert.equal(waiting.deliver,false);
  const blocked = taskRights({...task,remaining_dependencies:1}, {id:3});
  assert.equal(blocked.contribute,true);
  assert.equal(blocked.start,false);
  assert.equal(blocked.deliver,false);
  task.status='done';
  assert.equal(taskRights(task,{id:2}).review,false);
  assert.equal(taskRights(task,{id:5}).review,true);
  assert.equal(taskRights(task,{id:1}).review,true);
  task.assignee_id=1;
  assert.equal(taskRights(task,{id:1}).needsReview,true);
  task.participants=[];
  assert.equal(taskRights(task,{id:1}).needsReview,false);
});

test('task progress, delivery and supplementation have guarded, versioned payloads',async () => {
  const {actionInput}=await import('./task-detail.js');
  const args = {task_id:4,expected_revision:6};
  const action = (name,values={},files=0) => actionInput(name,4,6,values,files);
  assert.deepEqual(action('start-task'),['update_my_task_status',{...args,status:'in_progress'}]);
  assert.deepEqual(action('save-progress',{note:' OK '}),['add_progress',{...args,content:'OK'}]);
  assert.throws(()=>action('save-progress',{note:' '}),/进度/);
  assert.throws(()=>action('submit-task'),/交付说明/);
  assert.deepEqual(action('submit-task',{},1),['update_my_task_status',{...args,status:'done',note:''}]);
  assert.deepEqual(action('finish-task'),['update_my_task_status',{...args,status:'done',note:''}]);
  assert.deepEqual(action('supplement-task',{supplement:'颜色'}),['update_assigned_task',{...args,supplement:'颜色'}]);
  assert.throws(()=>action('cancel-task',{cancelReason:'重复',replacement:'4'}),/有效编号/);
  assert.throws(()=>actionInput('start-task',4,0,{}),/版本/);
});

test('retrying interrupted file uploads preserves batch identity and order without resending previous files',async () => {
  const {uploadBatch,sendBatch} = await import('./uploads.js');
  const files = ['one','two'].map(s=>new File([s],s+'.txt'));
  assert.throws(()=>uploadBatch(files,{limit:1}),/最多/);
  assert.equal(uploadBatch(files).purpose, 'material');
  const batch = uploadBatch(files, {purpose:'task_delivery'});
  const requests=[];
  const controller=new AbortController();
  const api=async(path,opts)=>{
    assert.equal(path,'/api/files');
    assert.equal(opts.body.get('batch_ref'),batch.ref);
    assert.equal(opts.body.get('purpose'),'task_delivery');
    requests.push([opts.body.get('file').name,opts.headers['Idempotency-Key']]);
    if (requests.length===2) throw Error('retry');
    return {file:{id:requests.length}};
  };
  await assert.rejects(sendBatch(batch,api,controller.signal),/已有 1/);
  assert.deepEqual(await sendBatch(batch,api,controller.signal),[1,3]);
  assert.deepEqual(await sendBatch(batch,api,controller.signal),[1,3]);
  assert.equal(requests.length,3);
  assert.notEqual(requests[0][1],requests[1][1]);
  assert.deepEqual(requests[1],requests[2]);
  controller.abort();
  await assert.rejects(sendBatch(batch,api,controller.signal),{name:'AbortError'});
});

test('activity escapes displayed content and keeps filenames and cursors separate',async () => {
  const {activityHTML} = await import('./task-detail.js');
  const ui = {esc:s=>String(s).replaceAll('<','&lt;').replaceAll('"','&quot;'),icon:()=>'',fmtBytes:String,fmtTime:String};
  const data = {
    files:[{id:6,output:true,name:'a"<b',caption:'<file'}],next_file_before:8,
    progress:[{author:'<user',content:'<script>'}],next_before:5, checklist:[{item:'<check'}],
  };
  const visible=activityHTML(data,'',ui);
  assert.doesNotMatch(visible,/<script>|<file|<user|<check/);
  assert.match(visible,/a&quot;&lt;b/);
  assert.match(visible,/file_before" data-before="8"/);
  assert.match(visible,/page="before" data-before="5"/);
  assert.doesNotMatch(activityHTML({progress:data.progress},'before',ui), /data-filename/);
});

test('exact links to archived tasks find history, empty filters stay empty', async () => {
  const {newTaskBoard,loadBoardPage}=await import('./task-board.js');
  const board={...newTaskBoard(),query:'#8',exact:8};
  const paths=[];
  const get=async url=>{
    const query = new URL(url,'https://nbco.test').searchParams;
    paths.push(query.get('filter'));
    assert.equal(query.get('q'),'#8');
    return {tasks:query.get('filter')==='history' ? [{id:8}] : [],counts:{all:0,history:1}};
  };
  await loadBoardPage(board,false,get);
  assert.deepEqual(paths,['all','history']);
  assert.equal(board.page.tasks[0].id,8);
  await loadBoardPage({...newTaskBoard(),query:'#8'},false,get);
  assert.deepEqual(paths,['all','history','all']);
});

test('the last formal return stays visible across new logs and resubmission, without duplicating the newest note', async () => {
  const { taskUpdatesHTML } = await import('./task-detail.js');
  const ui = { esc: text => text.replaceAll('<','&lt;'), fmtTime: () => '12-20 15:00' };
  const note = { id:3, author:'<负责人>', content:'请核对 <文件>' };
  const task = { status:'in_progress', latest_progress_id:3, latest_progress:note.content, last_rejection:note };
  const single = taskUpdatesHTML(task,ui);
  assert.equal(single.match(/请核对/g)?.length,1);
  assert.doesNotMatch(single,/<负责人>|<文件>|最新进度/);
  assert.match(single,/返工要求/);
  const updated = taskUpdatesHTML({...task,status:'done',latest_progress_id:5,latest_progress:'补交完成'},ui);
  assert.match(updated,/已重新提交.*上次退回意见.*请核对.*最新进度.*补交完成/);
  assert.doesNotMatch(taskUpdatesHTML({ latest_progress:'验收未通过：普通进度' },ui),/返工要求/);
});

test('a long review can be expanded to its final instruction without breaking multibyte text',async()=>{
  const { taskUpdatesHTML } = await import('./task-detail.js');
  const content = '核'.repeat(239) + '🔎' + '对'.repeat(11755) + '请核对链接';
  const html = taskUpdatesHTML({ status:'in_progress', last_rejection:{ id:4, content } },{ esc: String, fmtTime:()=>'' });
  assert.match(html,/🔎<details/);
  assert.match(html,/请核对链接<\/details>/);
  assert.doesNotMatch(html,/�/);
});

async function liveBoard(t, api) {
  const {newTaskBoard,watchTaskBoard}=await import('./task-board.js');
  t.mock.timers.enable({apis:['setTimeout']});
  global.document=Object.assign(new EventTarget(), {hidden:false});
  const changes=new EventTarget();
  const board={...newTaskBoard(),page:{as_of:'old',counts:{all:1},tasks:[{id:5,revision:1}]}};
  const owner={board,inbox:{changes},route:'tasks',controller:new AbortController(),taskDrafts:new Map()};
  t.after(()=>{ owner.controller.abort(); delete global.document; });
  const renders=[];
  watchTaskBoard(owner, api, old=>renders.push(old));
  return {
    owner,board,renders,notify:()=>changes.dispatchEvent(new Event('arrival')),
    tick:async n=>{t.mock.timers.tick(n);await new Promise(setImmediate);},
  };
}

test('a burst of arrivals re-reads only the active scope and preserves the last good page on failure',async t=>{
  const paths=[];
  const updated={as_of:'now',counts:{all:1},tasks:[{id:5,revision:2}]};
  const {board,renders,notify,tick}=await liveBoard(t,async (path,opts)=>{
    paths.push({path,opts});
    if(paths.length===1) throw new Error('offline');
    return {...updated,as_of: String(paths.length)};
  });
  const old=board.page;
  Object.assign(board,{role:'mine',scope:{ids:{project_id:2}},query:'A & B'});
  await tick(30000);
  assert.equal(paths.length,0);
  notify(); notify();
  await tick(250);
  assert.equal(paths.length,1);
  assert.equal(paths[0].opts.quiet,true);
  const params=new URL(paths[0].path,'http://localhost').searchParams;
  assert.equal(params.get('role'),'mine');
  assert.equal(params.get('project_id'),'2');
  assert.equal(params.get('q'),'A & B');
  assert.equal(board.page,old);
  assert.equal(board.error,'');
  await tick(5100);
  assert.equal(paths.length,2);
  assert.equal(board.page.tasks[0].revision,2);
  assert.deepEqual(renders,[old]);
  notify();
  await tick(250);
  assert.equal(paths.length,3);
  assert.equal(renders.length,1);
});

test('arrival reads yield to user filters, pending writes, visibility and route navigation',async t=>{
  const {loadBoardPage}=await import('./task-board.js');
  const calls=[];
  const {board,owner,renders,notify,tick}=await liveBoard(t,(_,opts)=>{
    const next=Promise.withResolvers();
    calls.push({next,opts});
    return next.promise;
  });
  document.hidden=true;
  notify();
  await tick(3000);
  assert.equal(calls.length,0);
  owner.taskDrafts.set(5,{pending:true});
  document.hidden=false;
  document.dispatchEvent(new Event('visibilitychange'));
  await tick(1000);
  assert.equal(calls.length,0);
  owner.taskDrafts.clear();
  await tick(600);
  assert.equal(calls.length,1);
  const previous=board.page;
  const history={counts:{all:1,history:1},tasks:[{id:4}]};
  board.filter='history';
  await loadBoardPage(board,false,async()=>history);
  calls[0].next.resolve(previous);
  await tick(750);
  assert.equal(board.page,history);
  assert.equal(board.filter,'history');
  notify();
  await tick(250);
  assert.equal(calls.length,2);
  notify();
  await tick(250);
  assert.equal(calls.length,2);
  owner.controller.abort();
  assert.equal(calls[1].opts.signal.aborted,true);
  calls[1].next.resolve(previous);
  await tick(30000);
  assert.equal(board.page,history);
  assert.equal(calls.length,2);
  assert.equal(renders.length,0);
});


test('a cancel draft cannot be sent as review feedback after a new submission',async()=>{
  const {actionInput,taskActionsHTML}=await import('./task-detail.js');
  const fields={cancelReason:'合并相同任务',replacement:'10'};
  const action=name=>actionInput(name,4,9,fields)[1];
  assert.equal(action('accept-task').comment,'');
  assert.throws(()=>action('reject-task'),/打回必须/);
  fields.reason='请补上清单';
  assert.equal(action('reject-task').reason,fields.reason);
  assert.equal(action('cancel-task').reason,fields.cancelReason);
  const view=taskActionsHTML({id:4,status:'done',assigner_id:1,revision:9},{id:1},
    {values:fields,revision:8},{esc:String,icon:()=>''});
  assert.match(view,/data-task-field="reason"[^>]*>请补上清单<\/textarea>/);
  assert.match(view,/class="task-cancel" open>/);
  assert.match(view,/data-task-field="cancelReason"[^>]*>合并相同任务<\/textarea>/);
  delete fields.cancelReason;
  assert.throws(()=>action('cancel-task'),/取消或合并任务必须/);
});

test('dispatch only renders allowed queue controls and never retries transport errors', async () => {
  const { dispatchHTML, sendDispatch } = await import('./task-board.js');
  const { requestJSON } = await import('./http-client.js');
  const esc = s => String(s).replaceAll('"','&quot;');
  const task = {id:7, execution:{dispatch_actions:['resume','retry','cancel','accept']}};
  assert.equal(dispatchHTML(task, esc), '');
  task.execution.dispatch_version = 'rt1"';
  const view = dispatchHTML(task, esc);
  assert.match(view, /data-version="rt1&quot;"/);
  assert.match(view, /恢复派发/);
  assert.match(view, /提前重试/);
  assert.doesNotMatch(view, /cancel|accept/);
  let attempts = 0;
  const original = global.fetch;
  global.fetch = async () => { attempts++; throw new Error("no response"); };
  try {
    const send = patch => sendDispatch(requestJSON, {id:'7', action:'resume',version:'v1', ...patch});
    assert.throws(() => send({id:'../7'}));
    assert.throws(() => send({action:'accept'}));
    assert.throws(() => send({version:''}));
    assert.throws(() => send({signal:AbortSignal.abort()}));
    assert.equal(attempts, 0);
    await assert.rejects(send({}), /连接中断/);
    assert.equal(attempts, 1);
  } finally { global.fetch = original; }
});
