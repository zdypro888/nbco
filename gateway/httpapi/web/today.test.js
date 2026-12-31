import test from "node:test";
import assert from "node:assert/strict";
import {todayRows,dayEdits,localDeadline} from "./today.js";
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
  assert.match(todayRows({items:[],total:0,later:0},false,0,ui),/data-new-item/);
});

test("day sources are labels, not markup or commands",()=>{
  const source='"><img src=x>';
  const item={title:"<script>",kind:"custom",source,action:"自建 · "+source,external_key:"secret",note:"private"};
  const html=todayRows({items:[item],total:1,later:0,sources:[source]},false,0,ui,source);
  assert.match(html,/data-day-source/);
  assert.match(html,/selected/);
  assert.match(html,/指定时间/);
  assert.doesNotMatch(html,/<img|<script|private|secret/);
});

test("editing text does not round timestamps or remove untouched fields",()=>{
  const item={title:"跟进",note:"一行",deadline:"2026-12-31T23:47:28.123+09:00"};
  const input=localDeadline(item.deadline);
  assert.deepEqual(dayEdits(item,"跟进","一行",input),{});
  assert.deepEqual(dayEdits(item,"跟进","",input),{note:""});
  assert.deepEqual(dayEdits(item,"跟进","一行",""),{clear_deadline:true});
  assert.deepEqual(dayEdits({}," 新待办 ","",""),{title:"新待办"});
});
