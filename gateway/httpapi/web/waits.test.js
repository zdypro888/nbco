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
