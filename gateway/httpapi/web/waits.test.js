import test from "node:test";
import assert from "node:assert/strict";
import {waitRows,waitTime} from "./waits.js";

test("task waits show the decision, impact, missing starts and clipped time",()=>{
  const ui={esc:s=>String(s).replaceAll("<","&lt;"),fmtTime:s=>s};
  const t={id:3,title:"<交付>",assignee:"小陈",action:"补充信息",actors:["小李"]};
  const wait={id:1,title:"测试",current:t,stage:"dependency",upstream:[t],downstream:[t],blocking:1,affected:1};
  const html=waitRows({days:7,total:1,stages:[{stage:"dependency",open:1,unknown:1,ended:0}],items:[wait]},0,ui);
  assert.doesNotMatch(html,/<交付>|NaN|undefined/);
  for(const item of ["起点未知","直接影响 1 项","先处理","小李 · 补充信息","小陈","data-task=\"3\""]) assert.ok(html.includes(item));
  assert.equal(waitTime(0),"不足 1 分钟");
  assert.equal(waitTime(3671),"1 小时 1 分");
  assert.equal(waitTime(86400*8),"8 天 0 小时");
});

test("only collapse matching visible decisions, preserve other work and totals",()=>{
  const ui={esc:String,fmtTime:String};
  const one={id:1,title:"复核",stage:"review",revision:3,upstream:[],current:{actors:["负责人"],action:"验收"}};
  const two={...one,id:2,stage:"input",title:"答复"};
  const report={total:2,days:7,items:[one,two],stages:[]};
  const mine={kind:"task",id:1,status:"done",revision:3};
  const show=rows=>waitRows(report,0,ui,rows);
  const html=show([mine]);
  assert.match(html,/团队等待<\/h2><span class="count">2<\/span>/);
  assert.match(html,/#2 答复[\s\S]*1 项已列入今日待办[\s\S]*#1 复核/);
  assert.match(show([mine,{...mine,id:2,status:"awaiting_input",needs_input:true}]),/2 项已列入/);
  for (const changed of [{kind:"custom"},{revision:2},{until:"明天"},{status:"in_progress"}]) {
    assert.doesNotMatch(show([{...mine,...changed}]),/wait-shared/);
  }
  assert.doesNotMatch(waitRows({...report,items:[{...one,stage:"dependency"}]},0,ui,[mine]),/wait-shared/);
});
