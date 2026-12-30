import test from "node:test";
import assert from "node:assert/strict";
import {todayRows} from "./today.js";
const ui={icon:n=>n,esc:s=>String(s).replaceAll("<","&lt;").replaceAll('"',"&quot;"),fmtTime:t=>t};
test("today keeps counts when paging and escapes titles",()=>{
  const item={kind:"task",title:'<a href="x">',action:"等待验收"};
  const page={items:[item],total:7,later:1};
  const html=todayRows(page,false,6,ui);
  assert.match(html,/2 \/ 2/);
  assert.match(html,/data-delay="0"/);
  assert.doesNotMatch(html,/<a href/);
  const later=todayRows({...page,items:[{...item,until:"明天"}]},true,0,ui);
  assert.match(later,/明天 再提醒/);
  assert.match(later,/稍后提醒<\/h2><span class="count">1<\/span>/);
  assert.match(later,/返回今日 · 7/);
  assert.match(later,/data-restore/);
  assert.equal(todayRows({items:[],total:0,later:0},false,0,ui),"");
});
