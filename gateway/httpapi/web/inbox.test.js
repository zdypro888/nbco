'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

test('inbox counters are bounded and late polls cannot undo a read or leak across sign-out', async t => {
  const { unreadLabel, watchInbox } = await import('./inbox.js');
  assert.equal(unreadLabel(0),'');
  assert.equal(unreadLabel(100),'99+');
  const badge = {};
  const document = Object.assign(new EventTarget(), {hidden:false, querySelector:()=>badge});
  global.document = document;
  t.after(()=>{delete global.document;});
  const owner={session:new AbortController(),me:{}};
  t.after(()=>owner.session.abort());
  let response=Promise.withResolvers();
  let calls=0;
  const watcher=watchInbox(owner,async path=>{
    assert.equal(path,'/api/inbox?count=1');
    calls++;
    return response.promise;
  });
  const first=watcher.refresh();
  await watcher.refresh();
  assert.equal(calls,1);
  watcher.update(1);
  response.resolve({unread:7});
  await first;
  assert.equal(owner.me.unread_notifications,1);
  assert.equal(badge.textContent,'1');
  document.hidden=true;
  await watcher.refresh();
  assert.equal(calls,1);
  document.hidden=false;
  response=Promise.withResolvers();
  const leaving=watcher.refresh();
  owner.session.abort();
  response.resolve({unread:3});
  await leaving;
  assert.equal(badge.textContent,'1');
});

test('inbox data is rendered as text, task and file actions need structured references', async () => {
  const { messageHTML } = await import('./inbox.js');
  const ui={esc:s=>s.replaceAll('<','&lt;').replaceAll('"','&quot;'),fmtTime:()=>'',icon:()=>''};
  const message={id:1, text:'<object> 任务 #2，文件 #3'};
  const plain=messageHTML(message,ui);
  assert.doesNotMatch(plain,/<object>|data-task=|data-file=/);
  assert.match(plain,/data-read="1"/);
  const linked=messageHTML({...message,task_id:23,file_name:'A"file.txt',read:true},ui);
  assert.doesNotMatch(linked,/data-read=/);
  assert.match(linked,/data-task="23"/);
  assert.match(linked,/data-file="1" data-filename="A&quot;file.txt"/);
});

test('new teams have permitted actions, returning teams can open their history', async () => {
  const {newTaskBoard,renderTaskBoard}=await import('./task-board.js');
  const board={...newTaskBoard(),page:{tasks:[],counts:{all:0,history:0}}};
  const ui={esc:String,fmtTime:()=>'',icon:()=>''};
  const first=renderTaskBoard(board,true,null,ui);
  assert.doesNotMatch(first,/invite-member|compose-task/);
  assert.match(first,/draft-goal/);
  const admin=renderTaskBoard(board,true,null,{...ui,canCreate:true,canInvite:true});
  assert.match(admin,/invite-member/);
  assert.match(admin,/compose-task/);
  board.page.counts.history=2;
  assert.match(renderTaskBoard(board,true,null,ui),/board-history/);
});

test('inbox distinguishes delayed delivery and already handled review versions', async () => {
  const { messageHTML } = await import('./inbox.js');
  const view = {esc:String,fmtTime:t=>t.slice(11,16),icon:()=>''};
  const msg = {id:7,text:'待验收',created_at:'2026-12-28T13:16:00Z'};
  assert.doesNotMatch(messageHTML(msg,view),/补发|已处理/);
  const delayed=messageHTML({...msg,event_at:'2026-12-28T12:10:00Z',superseded:true},view);
  assert.match(delayed,/补发.+12:10/);
  assert.match(delayed,/验收已处理/);
  assert.doesNotMatch(delayed,/data-task=/);
});

test('visible tabs follow new counts and pause on hide, logout or an older server', async t => {
  const { watchInbox } = await import('./inbox.js');
  t.mock.timers.enable({apis:['setTimeout']});
  const badge={};
  const doc=Object.assign(new EventTarget(), {hidden:false,querySelector:()=>badge});
  global.document=doc;
  const owner={session:new AbortController(),me:{unread_notifications:0}};
  t.after(()=>{owner.session.abort(); delete global.document;});
  const requests=[];
  const inbox=watchInbox(owner,(path, options)=>{
    const pending=Promise.withResolvers();
    requests.push({path,options,pending});
    return pending.promise;
  });
  let changes=0, arrivals=0;
  inbox.changes.addEventListener('arrival',()=>arrivals++);
  inbox.changes.addEventListener('change',()=>changes++);
  t.mock.timers.tick(350);
  assert.equal(requests[0].path,'/api/inbox?count=1&known=0');
  assert.ok(requests[0].options.timeoutMs>25000);
  requests[0].pending.resolve({unread:1,watch:true});
  await Promise.resolve();
  assert.equal(changes,1);
  assert.equal(badge.textContent,'1');
  t.mock.timers.tick(350);
  assert.equal(requests[1].path,'/api/inbox?count=1&known=1');
  doc.hidden=true;
  doc.dispatchEvent(new Event('visibilitychange'));
  assert.equal(requests[1].options.signal.aborted,true);
  requests[1].pending.resolve({unread:5,watch:true});
  await Promise.resolve();
  t.mock.timers.tick(60000);
  assert.equal(requests.length,2);
  doc.hidden=false;
  doc.dispatchEvent(new Event('visibilitychange'));
  t.mock.timers.tick(1);
  assert.equal(requests.length,3);
  requests[2].pending.resolve({unread:1});
  await Promise.resolve();
  t.mock.timers.tick(44000);
  assert.equal(requests.length,3);
  assert.equal(changes,1);
  t.mock.timers.tick(1100);
  assert.equal(requests.length,4);
  const manual=inbox.refresh();
  assert.equal(requests[3].options.signal.aborted,true);
  assert.equal(requests[4].path,'/api/inbox?count=1');
  requests[4].pending.resolve({unread:0});
  await manual;
  assert.equal(changes,2);
  assert.equal(arrivals,1);
  owner.session.abort();
  t.mock.timers.tick(60000);
  assert.equal(requests.length,5);
});
