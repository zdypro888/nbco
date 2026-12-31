'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

test('follow-up rows distinguish observation and task, and escape untrusted text', async () => {
  const { followupRow } = await import('./task-followups.js');
  const esc = value => String(value).replaceAll('<', '&lt;').replaceAll('>', '&gt;');
  const ui = { esc, fmtTime: String, statusPill: esc, canCreate: false };
  const fact = { id: 7, kind: 'risk', title: '<img src=x>', content: '<script>alert()</script>', group: '<p>test', source_url:'javascript:foo' };
  const html = followupRow(fact, ui);
  assert.doesNotMatch(html, /<img|<script>|<p>test|javascript:|data-create/);
  assert.match(html, /风险/);
  assert.match(html, /data-choose/);
  assert.match(html, /data-ignore/);
  assert.match(html, /data-handled/);
  const hint = followupRow({ ...fact, suggested_id:5, suggested_title:'<hint>' }, ui);
  assert.match(hint, /群里提到 #5 · &lt;hint&gt;/);
  assert.doesNotMatch(hint, /data-link|data-open/);
  const linked = followupRow({ ...fact, source_url:'https://t.me/c/111/222', review_id:4, outcome:'link', task_id:8, task_title:'<task>', assignee:'<name>', task_status:'accepted' }, ui);
  assert.doesNotMatch(linked, /<task>|<name>|data-create|data-ignore|data-choose/);
  assert.match(linked, /accepted/);
  assert.match(linked, /data-restore/);
  assert.match(linked, /查看原消息/);
  assert.match(followupRow({ ...fact, review_id: 3, outcome:'link' }, ui), /已不可见/);
  assert.match(followupRow({ ...fact, review_id: 5, outcome:'handled', reviewed_at:'10:50' }, ui), /已跟进[\s\S]*10:50/);
});

test('task confirmation sends the reviewed copy only, with project and assignee checks before side effects', async () => {
  const { submitAssignment } = await import('./task-compose.js');
  const followup = { id: 7, title: '群标题', content: '观察', group: '私有', project_id: 4 };
  const values = new Map([['title','修改后的任务'], ['description','确认后的说明'], ['assignee','auto'], ['project','4']]);
  const submit = send => submitAssignment(values, send, assert.fail, new AbortController().signal, followup);
  await assert.rejects(submit(assert.fail), /负责人/);
  values.set('assignee','2');
  values.set('project','new');
  values.set('projectName','新项目');
  await assert.rejects(submit(assert.fail), /对应的项目/);
  values.set('project','4');
  const result = await submit(async (name, args) => {
    assert.equal(name, 'assign_task');
    assert.deepEqual(args, { title:'修改后的任务', description:'确认后的说明', project_id:4, assignee_id:2, priority:'normal', followup_id:7 });
    return { data: { task_id: 9, created: true } };
  });
  assert.equal(result.id, 9);
});

test('grouping matches exact versions, shows latest first and never selects by itself', async () => {
  const { followupGroups, selectionRows, followupRow } = await import('./task-followups.js');
  const esc = value => String(value).replaceAll('<', '&lt;').replaceAll('>', '&gt;');
  const ui = { esc, fmtTime: String };
  const items = [6,5,4,3].map(id => ({ id, kind:'risk', hint:true, version:id+':2',
    title:'记录'+id+' <img>', content:'<script>摘要', group:'<group>', source_url:'javascript:foo' }));
  const refs = items.map(({id,version})=>({id,version}));
  const groups = [[refs[3], refs[0], refs[1]]];
  const result = followupGroups(items, {count:4,groups});
  assert.deepEqual(result.groups[0].map(row=>row.id),[6,5,3]);
  assert.deepEqual(result.others.map(row=>row.id),[4]);
  const html = selectionRows({...result,selected:new Set()},ui);
  assert.doesNotMatch(html,/checked|<img|<script|<group|javascript:|data-confirm|data-ignore/);
  assert.match(html,/最新<\/b> 记录6/);
  assert.match(html,/本组只选较早的 2 条/);
  assert.equal((html.match(/data-pick=/g)||[]).length,4);
  assert.match(selectionRows({...result,selected:new Set([3])},ui), /data-pick="3" checked/);
  const normal = followupRow(items[0], ui);
  assert.match(normal, /线索/);
  assert.doesNotMatch(normal,/风险/);
  for (const data of [null, {count:3,groups}, {count:4,groups:null},
    ...[[[refs[0]]],[[refs[3],refs[3]]],[[refs[0],refs[1]],[refs[0],refs[2]]],
      [[refs[0],{id:11,version:'11:2'}]],[[refs[0],{id:3,version:'3:3'}]]].map(groups=>({count:4,groups}))]) {
    assert.throws(()=>followupGroups(items,data),/重新读取/);
  }
  assert.deepEqual(followupGroups(items,{count:4,groups:[]}).others,items);
});
