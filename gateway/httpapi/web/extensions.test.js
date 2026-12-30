import test from "node:test";
import assert from "node:assert/strict";
import {programDiff,programReview} from "./extensions.js";

test("review displays complete changes and escapes submitted content",()=>{
  assert.equal(programDiff("a\nb","a\nb"),"");
  assert.equal(programDiff("a\nb\nz","a\nc\nd\nz"),"第 2 行起\n- b\n+ c\n+ d");
  assert.equal(programDiff("a\nz","a\nb\nz"),"第 2 行起\n+ b");
  const esc=s=>String(s).replaceAll("<","&lt;");
  const prior={name:"team_compare",runtime:"python",description:"对账",source:"print(7)",schema:{type:"object"}};
  const review={id:1,status:"tested",version:3,current:true,author:"<作者>",author_id:2,prior,
    definition:{...prior,source:"<源码>"},example:{args:{},expected:"<预期>",sample:"<模拟>"}};
  const data={review,people:[{id:2,name:"<成员>"}],runtime:true,certified:true};
  const admin={me:{id:1,is_superadmin:true},esc};
  const result=programReview(data,{passed:true,output:"<产物>"},admin);
  assert.doesNotMatch(result,/<作者>|<成员>|<产物>|<模拟>|<预期>|<源码>/);
  assert.match(result,/\- print\(7\)/);
  assert.match(result,/确认发布/);
  assert.doesNotMatch(result,/撤回申请/);
  const author=programReview(data,null,{me:{id:2},esc});
  assert.match(author,/撤回申请/);
  assert.doesNotMatch(author,/确认发布|退回给作者|重新试跑|&lt;成员/);
  data.certified=false;
  assert.doesNotMatch(programReview(data,null,admin),/确认发布/);
  review.current=false;
  assert.doesNotMatch(programReview(data,null,admin),/确认发布|断网试跑/);
  review.status="published";
  assert.match(programReview(data,null,admin),/停用此版本/);
});
