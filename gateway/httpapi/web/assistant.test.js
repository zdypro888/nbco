'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');

test('assistant restores only the active topic as bounded, chronological display pairs', async () => {
  const {historyMessages} = await import('./assistant.js');
  const current={session_id:7};
  const page={...current,items:[
    {...current,id:77,question:'second',answer:'b',actions:['ignore'],tools:[{}]},
    {...current,id:71,question:'first',answer:'a'},
    {session_id:5,question:'older',answer:'never'},
  ]};
  const messages=historyMessages(page);
  assert.deepEqual(messages.map(m=>m.content),['first','a','second','b']);
  assert.equal(messages[0].contentFormat,'text');
  assert.deepEqual(messages.map(m=>m.flowId),['history-71','history-71','history-77','history-77']);
  assert.equal(new Set(messages.map(m=>m.id)).size,messages.length);
  assert.deepEqual(historyMessages({...page,items:[page.items[0]]}),messages.slice(-2));
  assert.equal(messages[1].contentFormat,'markdown');
  assert.equal('tools' in messages[2],false);
  assert.equal('actions' in messages[3],false);
  assert.deepEqual(historyMessages({...page,session_id:10}),[]);
  const many=historyMessages({...current,items:Array.from({length:16},()=>({...current,question:'甲'.repeat(4096),answer:'乙'.repeat(8192)}))});
  assert.equal(many.length,26);
  assert.equal(many.at(-1).role,'assistant');
});

test('history viewer escapes both sides of a conversation', async () => {
  const {historyRows} = await import('./assistant.js');
  const html=historyRows({session_id:7,items:[{session_id:4,question:'<input>',answer:'<img>'}]},
    {esc:text=>text.replaceAll('<','&lt;'),fmtTime:()=>''});
  assert.match(html,/以往话题/);
  assert.match(html,/&lt;input>/);
  assert.match(html,/&lt;img>/);
  assert.doesNotMatch(html,/<input>|<img>/);
});

test('workspace assets load once across views and a failed stylesheet can retry alone', async t => {
  const {loadWorkspaceAssets} = await import('./assistant.js');
  const nodes=[];
  global.document={
    createElement:kind=>({kind,remove(){this.removed=true;}}),
    head:{append:element=>nodes.push(element)},
  };
  global.window={};
  t.after(()=>{delete global.document; delete global.window;});
  const first=loadWorkspaceAssets(true);
  const second=loadWorkspaceAssets(true);
  assert.deepEqual(nodes.map(n=>n.kind),['link','script']);
  assert.match(nodes[1].src,/^\/ui\/ihtml-chat\.js\?v=/);
  assert.match(nodes[0].href,/^\/ui\/ihtml-chat\.css\?v=/);
  window.ihtml={version:"__IHTML_VERSION__",mountChat(){}};
  nodes[1].onload();
  nodes[0].onerror();
  await Promise.all([assert.rejects(first,/加载失败/),assert.rejects(second,/加载失败/)]);
  assert.equal(nodes[0].removed,true);
  const again=loadWorkspaceAssets(true);
  assert.equal(nodes[2].kind,'link');
  nodes[2].onload();
  await again;
  await loadWorkspaceAssets(true);
  assert.equal(nodes.length,3);
  const full=loadWorkspaceAssets();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(nodes.length,5);
  assert.match(nodes[3].href,/^\/ui\/ihtml-workspace\.css\?v=/);
  assert.match(nodes[4].src,/^\/ui\/ihtml-workspace\.js\?v=/);
  nodes[3].onload();
  nodes[4].onload();
  await assert.rejects(full,/加载失败/);
  const retry=loadWorkspaceAssets();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(nodes[5].src,nodes[4].src);
  window.ihtml.mount=()=>{};
  window.ihtml.workspaceReady=true;
  nodes[5].onload();
  await retry;
  await loadWorkspaceAssets();
  assert.equal(nodes.length,6);
});

test('a pending preview anchors to the current question after complete pairs', async () => {
  const {historyMessages} = await import('./assistant.js');
  const pending = {message_id:'pending-20',question:'请核对这次操作',operations:[{id:'preview-1'}]};
  const page = {session_id:7,items:[{id:15,session_id:7,question:'任务如何',answer:'已验收'}],pending};
  const messages = historyMessages(page);
  assert.equal(messages.length,3);
  assert.deepEqual(messages[2],{id:'pending-20',role:'user',content:pending.question,contentFormat:'text'});
  const long = historyMessages({...page,items:Array.from({length:70},(_,id)=>({...page.items[0],id}))});
  assert.equal(long.length,99);
  assert.equal(long[0].role,'user');
  assert.equal(long.at(-1).id,pending.message_id);
  assert.equal(new Set(long.map(m=>m.id)).size,long.length);
});
