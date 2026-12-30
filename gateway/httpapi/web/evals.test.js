import test from "node:test";
import assert from "node:assert/strict";
import { evalPanel,runSummary } from "./evals.js";

test("counterpart deltas require a matching case and do not replace baseline status",()=>{
  const ui={esc:s=>String(s).replaceAll("<","&lt;"),fmtTime:()=>"日期",queueSection:(t,n,s,a)=>a+s};
  const baseline={id:7,case_id:2,status:"passed",case_name:"案例",details:{duration_ms:10,input_tokens:20,output_tokens:4,question_turns:1}};
  const candidate={...baseline,id:8,status:"failed",details:{baseline_id:7,variant:"candidate",duration_ms:30,input_tokens:10,output_tokens:4,turns:[{role:"employee",channel:"api",output:"<私聊>"}]}};
  assert.deepEqual(runSummary(baseline),{tokens:24,questions:1,ms:10});
  const data={cases:[{id:2,user_input:"<示例>",enabled:true,name:"案例",channel:"api"}],runs:[candidate,baseline]};
  const text=evalPanel(data,false,ui);
  assert.match(text,/对照基准 #7 · 通过 → 未通过/);
  assert.match(text,/Token -10/);
  assert.doesNotMatch(text,/<私聊>|<示例>/);
  assert.ok(text.indexOf("通过")<text.indexOf("未通过"));
  candidate.case_id=4;
  assert.doesNotMatch(evalPanel(data,false,ui),/对照基准/);
});
