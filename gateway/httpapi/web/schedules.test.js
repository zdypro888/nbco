'use strict';

const test = require("node:test");
const assert = require("node:assert/strict");

test("only an explicit block on the latest failed receipt explains how to unblock Telegram", async () => {
  const { scheduleActions } = await import("./schedules.js");
  const render = (last_delivery, last_delivery_issue) => scheduleActions(
    {id:1, status:"done", last_delivery, last_delivery_issue}, {id:2}, String);
  assert.match(render("failed", "telegram_blocked"), /投递失败.*Telegram.*解除屏蔽/);
  assert.doesNotMatch(render("delivered", "telegram_blocked"), /解除屏蔽/);
  assert.match(render("suppressed", "telegram_blocked"), /已跳过.*解除屏蔽.*\/start.*不会补发/);
  assert.doesNotMatch(render("suppressed", ""), /解除屏蔽/);
  assert.doesNotMatch(render("failed", "unknown"), /解除屏蔽|unknown/);
});

test("one-off reminders send a UTC instant and weekly reminders preserve organization wall time", async () => {
  const { scheduleInput, frequency } = await import("./schedules.js");
  const values = new FormData();
  values.set("kind","once");
  values.set("message","  提交进度  ");
  values.set("at","2027-01-07T19:38");
  assert.deepEqual(scheduleInput("create-schedule",null,values,0), [
    "schedule_once", { at:new Date(2027,0,7,19,38).toISOString(), message:"提交进度" },
  ]);
  assert.throws(()=>scheduleInput("create-schedule",null,values,new Date(2027,0,8)),/未来/);
  values.set("kind","daily");
  values.set("daily_at","08:20");
  assert.throws(()=>scheduleInput("create-schedule",null,values),/日期/);
  for (let i=1;i<=5;i++)values.append("day",String(i));
  const [op,args] = scheduleInput("create-schedule",null,values);
  assert.equal(op,"schedule_recurring_push");
  assert.deepEqual(args,{mode:"message",target:"self",daily_at:"08:20",weekdays:"1,2,3,4,5",content:"提交进度"});
  assert.equal(frequency({...args,kind:"daily"},"Asia/Shanghai"),"周一至周五 08:20（Asia/Shanghai）");
});

test("incomplete recurring schedules do not invent a time or show raw JS values", async () => {
  const { frequency } = await import("./schedules.js");
  for (const daily_at of [undefined, "", "24:00", "09:62"]) {
    assert.equal(frequency({kind:"daily", daily_at}, "Asia/Shanghai"), "提醒时间待核对");
  }
  for (const interval_s of [undefined, 0, -60, 1.5]) {
    assert.equal(frequency({kind:"repeat", interval_s}), "提醒间隔待核对");
  }
  assert.equal(frequency({kind:"repeat", interval_s:3600}), "每 1 小时");
  assert.equal(frequency({kind:"daily", daily_at:"00:00"}, "UTC"), "每天 00:00（UTC）");
  assert.equal(frequency({kind:"daily", daily_at:"19:05", weekdays:"6,7"}), "每周六、日 19:05");
  assert.equal(frequency({kind:"daily", daily_at:"19:05", weekdays:"1,8"}), "提醒日期待核对");
  assert.equal(frequency({kind:"unknown"}), "提醒规则待核对");
});

test("timing edits target the displayed generation and do not change recipients or instructions",async () => {
  const { scheduleInput, scheduleActions, scheduleFilter, schedulePath } = await import("./schedules.js");
  const s = {id:23,kind:"daily",status:"active",targets_viewer:true,created_by:4,recipient_policy:"optional",delivery_enabled:true,occurrence_generation:2};
  const fields = new FormData();
  fields.set("daily_at","09:11");
  fields.set("day","7");
  fields.set("message","new wording");
  assert.deepEqual(scheduleInput("edit-schedule",s,fields),["update_schedule",{
    schedule_id:23,expected_generation:2,daily_at:"09:11",weekdays:"7",
  }]);
  assert.deepEqual(scheduleInput("cancel-schedule",s,fields),["cancel_schedule",{schedule_id:23,expected_generation:2}]);
  assert.deepEqual(scheduleInput("subscribe-schedule",s,fields),["set_schedule_subscription",{scope:"schedule",schedule_id:23,enabled:false}]);
  const member = {id:5};
  const actions = scheduleActions(s,member,String);
  assert.match(actions,/仅我停止接收/);
  assert.doesNotMatch(actions,/取消共享|调整时间/);
  assert.doesNotMatch(scheduleActions({...s,recipient_policy:"mandatory"},member,String),/subscribe-schedule/);
  assert.doesNotMatch(scheduleActions({...s,status:"done"},{id:4},String),/cancel-schedule/);
  assert.match(schedulePath(scheduleFilter(23)),/q=%2323/);
});

test("the Web receipt formats the stored instant in the same zone as the list",async()=>{
  const {scheduleReceipt} = await import("./schedules.js");
  const result={data:{schedule_id:52,fire_at:"2026-12-28T17:28:00Z"},result:"2026-12-29 01:28"};
  const message=scheduleReceipt("create-schedule",result,value=>{
    assert.equal(value,result.data.fire_at);
    return "12-29 02:28";
  });
  assert.match(message,/本地时间 12-29 02:28/);
  assert.doesNotMatch(message,/01:28/);
});

test("visible reminders follow server time, then the separate delivery receipt", async t=>{
  const {watchSchedules, nextScheduleCheck} = await import("./schedules.js");
  const first = {server_time:"2031-01-01T00:00:00Z", schedules:[
    {id:9, status:"active", fire_at:"2031-01-01T00:00:05Z"},
  ]};
  const firing = {schedules:[{id:9,status:"done",last_delivery:"processing"}]};
  const sent = {schedules:[{id:9,status:"done",last_delivery:"delivered"}]};
  assert.equal(nextScheduleCheck(first),5500);
  assert.equal(nextScheduleCheck(firing, 40),30000);
  assert.equal(nextScheduleCheck(sent),Infinity);
  t.mock.timers.enable({apis:["Date","setTimeout"], now:10});
  global.document = Object.assign(new EventTarget(), {hidden:false});
  const controller = new AbortController();
  t.after(()=>{controller.abort(); delete global.document;});
  const requests = [];
  const updated = [];
  const read = () => {
    const request = Promise.withResolvers();
    requests.push(request);
    return request.promise;
  };
  watchSchedules(first, read, data=>updated.push(data), controller.signal);
  t.mock.timers.tick(5400);
  assert.equal(requests.length,0);
  document.hidden = true;
  document.dispatchEvent(new Event("visibilitychange"));
  t.mock.timers.tick(1200);
  assert.equal(requests.length,0);
  document.hidden = false;
  document.dispatchEvent(new Event("visibilitychange"));
  t.mock.timers.tick(1);
  assert.equal(requests.length,1);
  requests[0].resolve(firing);
  await Promise.resolve();
  assert.deepEqual(updated,[firing]);
  t.mock.timers.tick(1500);
  requests[1].resolve({...firing,server_time:"2031-01-01T00:00:08Z"});
  await Promise.resolve();
  assert.equal(updated.length,1);
  t.mock.timers.tick(3000);
  requests[2].resolve(sent);
  await Promise.resolve();
  t.mock.timers.tick(80000);
  assert.equal(requests.length,3);
  assert.deepEqual(updated,[firing,sent]);
});

test("reminder refresh backs off on errors and never updates a route after leaving", async t=>{
  const {watchSchedules} = await import("./schedules.js");
  t.mock.timers.enable({apis:["Date","setTimeout"]});
  global.document = Object.assign(new EventTarget(), {hidden:false});
  t.after(()=>{delete global.document;});
  const page={schedules:[{last_delivery:"pending"}]};
  const controller=new AbortController();
  const retry=Promise.withResolvers();
  let calls=0;
  watchSchedules(page,()=>++calls===1 ? Promise.reject(Error("offline")) : retry.promise,
    ()=>assert.fail("updated a closed view"),controller.signal);
  t.mock.timers.tick(1500);
  await Promise.resolve();
  t.mock.timers.tick(29999);
  assert.equal(calls,1);
  t.mock.timers.tick(1);
  assert.equal(calls,2);
  controller.abort();
  retry.resolve({schedules:[]});
  await Promise.resolve();
  t.mock.timers.tick(90000);
  assert.equal(calls,2);
});
