'use strict';

const test = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const path = require("node:path");
const source = fs.readFileSync(path.join(__dirname, "app.js"), "utf8");

test("member filters survive paging and last page detection", async () => {
  const { newDirectory, moveDirectory, readDirectory } = await import("./library.js");
  const page = newDirectory({ q: "A & B", status: "active", kind: "worker" });
  const rows = Array.from({ length: 125 }, (_, i) => ({user_id: i + 1}));
  const api = async target => {
    const url = new URL(target, "https://nbco.test");
    const {q, status, kind, limit, offset} = Object.fromEntries(url.searchParams);
    assert.equal(url.pathname, "/api/users");
    assert.equal(q, page.filters.q);
    assert.equal(kind, "worker");
    assert.equal(status, "active");
    return {users: rows.slice(+offset, +offset + +limit)};
  };
  let current = page;
  const ids = [];
  do {
    const result = await readDirectory("people",current,api);
    ids.push(...result.users.map(u => u.user_id));
    current = moveDirectory(result.page, "next");
    if (!result.page.next) break;
  } while (ids.length <= 125);
  assert.deepEqual(ids, rows.map(u => u.user_id));
  assert.equal(current.cursor,100);
  assert.equal(moveDirectory(current, "previous").cursor,75);
});

test("file history uses exclusive cursors, selected files survive a page turn and viewing a file does not add it", async () => {
  const { newDirectory, readDirectory, moveDirectory, fileRows, setFileSelection, findFile, selectionList, ownMaterial } = await import("./library.js");
  const file = id => ({ id, original_name: "<name" + id + ">", purpose: "task_delivery" });
  const first = await readDirectory("files",newDirectory({ q: "100%" }),async target => {
    const {scope,q,before} = Object.fromEntries(new URL(target, "https://nbco.test").searchParams);
    assert.equal(scope,"library");
    assert.equal(q, "100%");
    assert.equal(before, undefined);
    return {files:[file(35),file(30)],next_before:30};
  });
  const state = { selectedFiles:new Map(), me:{id:1}, selected:{kind:"file",id:35}, files:first.files };
  setFileSelection(state.selectedFiles,[file(30)],true);
  const esc = text => String(text).replaceAll("<","&lt;");
  const html = fileRows(state,true,{esc,fmtBytes:String,fmtTime:String,typeLabel:()=>"",icon:()=>""});
  assert.match(html,/任务交付/);
  assert.doesNotMatch(html,/<name/);
  assert.match(html,/toggle-file" data-id="30" checked/);
  assert.doesNotMatch(html,/toggle-file" data-id="35" checked/);
  const second = await readDirectory("files",moveDirectory(first.page,"next"),async target => {
    assert.match(target,/before=30/);
    return {files:[file(28)]};
  });
  state.files = second.files;
  assert.equal(findFile(state,30).id,30);
  setFileSelection(state.selectedFiles,[file(28),file(28)],true);
  assert.deepEqual([...state.selectedFiles.keys()],[30,28]);
  setFileSelection(state.selectedFiles,[file(30)],false);
  assert.equal(selectionList(state.selectedFiles,esc).includes("30"),false);
  assert.equal(moveDirectory(second.page,"previous").cursor,0);
  const item = { owner_id:1,files:[file(19)] };
  assert.ok(ownMaterial(item,1));
  assert.ok(!ownMaterial(item,2));
  assert.ok(!ownMaterial({...item,task_id:299},1));
  assert.ok(!ownMaterial({...item,source:"workflow"},1));
});

test("links use exact project or assignee IDs inside the authorized task board",async () => {
  const { taskScope, newTaskBoard, loadBoardPage } = await import("./task-board.js");
  const scope = taskScope(new URLSearchParams("project_id=9&assignee_id=4&q=anything"));
  assert.deepEqual(scope.ids,{project_id:9,assignee_id:4});
  assert.equal(taskScope(new URLSearchParams("project_id=-5&assignee_id=no")),null);
  const board = {...newTaskBoard(),scope};
  await loadBoardPage(board,false,async path => {
    const params = new URL(path,"https://nbco.test").searchParams;
    assert.equal(params.get("project_id"),"9");
    assert.equal(params.get("assignee_id"),"4");
    assert.equal(params.has("q"),false);
    return {tasks:[],counts:{all:0}};
  });
  assert.equal(board.error,"");
});

test("workflow retry only reuses an identical uncertain action, and plain errors are not success",async () => {
  const keys = [], refreshed = [], errors = [];
  const state = {route:"files", workflowRetries:new Map(),selectedFiles:new Map([[11,{}]])};
  const ctx = vm.createContext({
    state, newRequestID:()=>String(keys.length+1),
    api:async (_,opts)=>{
      keys.push(opts.headers["Idempotency-Key"]);
      if(keys.length===1) throw new Error("timeout");
      if(keys.length===2) return {result:"no worker"};
      return {status:"accepted",data:{task_id:81}};
    },
    document:{querySelector:()=>null},addLog(){},setResult:(msg,ok)=>{if(ok===false)errors.push(msg);},
    loadRoute:async (route,{taskID})=>refreshed.push([route,taskID]),
  });
  vm.runInContext(source.slice(source.indexOf("function workflowFeedback("),source.indexOf("async function applyModel(")),ctx);
  for (const instruction of ["A","A","B"]) await ctx.submitWorkflow("material_intake",{file_ids:[11],instruction},"ok");
  assert.deepEqual(keys,["1","1","3"]);
  assert.deepEqual(errors,["timeout","no worker"]);
  assert.deepEqual(refreshed,[["tasks",81]]);
});

test("assistant artifacts use the private file download path", async () => {
  const { fileRows } = await import("./library.js");
  const html = fileRows({ files: [{id: 27, original_name:"报表.xlsx",purpose:"toolbox"}]}, false, {
    esc: String, fmtTime: () => "", fmtBytes: () => "1 KB", icon: () => "",
  });
  assert.match(html, /#27 · 助手产物/);
  assert.match(html, /data-action="download-file" data-id="27"/);
});

test("work results follow the visible member ID and selected window", async () => {
  const { newDirectory, readDirectory, memberRows, directorySearch } = await import("./library.js");
  const data = await readDirectory("people", newDirectory({ work_days: "7" }), async target => {
    assert.equal(new URL(target, "https://nbco.test").searchParams.get("work_days"), "7");
    return {
      users: [{user_id: 1, name: "A"}, {user_id: 2, name: "A"}],
      work_results: [{user_id: 2, accepted: 3, returned: 1, self_closed: 2, first_reviewed: 0, timed: 2, on_time: 1,
        independent_jobs: 5, missing_submission: 1, open: 4, waiting_input: 1, overdue: 2, pending_review: 3}],
    };
  });
  const ui = { esc: String, statusPill: () => "", fmtTime: () => "" };
  assert.match(directorySearch("people", data.page, String), /value="7" selected/);
  assert.doesNotMatch(memberRows([data.users[0]], ui), /近 7 天/);
  const html = memberRows([data.users[1]], ui);
  for (const label of ["近 7 天", "验收通过 3", "退回 1", "自行归档 2", "无首次验收", "按时提交 1/2", "待验收 3", "委托工作机成功 5"]) {
    assert.ok(html.includes(label), label);
  }
  assert.doesNotMatch(html, /0\/0|undefined|NaN/);
  const empty = memberRows([{ user_id: 3, name: "B", work: { days: 7 } }], ui);
  assert.match(empty, /暂无交付记录/);
  assert.doesNotMatch(empty, /<details|undefined/);
});

test("material counts are independent of row limits and selection stays owner-only", async () => {
  const { readMaterials, materialPager, materialSummary, ownMaterial, visibleMaterials, materialRows } = await import("./library.js");
  const response = {
    offset: 8, total: 77, mine_total: 2, file_links: 89, has_more: true, visibility: "company",
    rows: [{ case_id: 22, title: "合同", owner_action: true, owner_id: 2, owner_name: "成员",
      files: [{file_id: 7, original_name: "附件A"}, {file_id: 8, original_name: "<附件B>"}] }],
  };
  const page = await readMaterials(path => {
    const url = new URL(path, "https://nbco.test");
    assert.equal(url.pathname, "/api/data/material_cases");
    assert.equal(url.searchParams.get("filter.active"), "true");
    assert.equal(url.searchParams.get("offset"), "8");
    assert.equal(url.searchParams.has("filter.mine"), false);
    return response;
  }, 8);
  assert.deepEqual(materialSummary(page), {title:"全公司待处理材料",summary:"77 组 · 89 个文件 · 我的 2 组"});
  assert.match(materialPager(page), /第 9–9 组，共 77 组/);
  const state = {me:{id:1}, materialPage:page, selectedFiles:new Map()};
  const [row] = visibleMaterials(state);
  assert.equal(row.id, 22);
  assert.deepEqual(row.files.map(f=>f.id), [7,8]);
  assert.ok(ownMaterial(row,2));
  assert.ok(!ownMaterial(row,1));
  assert.ok(!ownMaterial({...row,owner_action:false},2));
  const html = materialRows(state,true,{ esc:s=>String(s).replaceAll("<","&lt;"), fmtTime:String, materialStatusPill:String });
  assert.match(html,/附件A、&lt;附件B/);
  assert.doesNotMatch(html,/toggle-material|<附件B/);
  assert.deepEqual(visibleMaterials({me:state.me,materials:[row]}),[]);
});

test("when a material page disappears, retry the first page without changing scope", async () => {
  const { readMaterials, materialSummary, materialPager } = await import("./library.js");
  const offsets=[];
  const page = await readMaterials(path => {
    const params = new URL(path,"https://nbco.test").searchParams;
    assert.equal(params.get("filter.mine"),"true");
    const offset = Number(params.get("offset"));
    offsets.push(offset);
    return {offset, total:0, file_links:0, mine_total:0, rows:[], visibility:"company"};
  },8,true);
  assert.deepEqual(offsets,[8,0]);
  assert.equal(materialSummary(page).title,"我的待处理材料");
  assert.equal(materialPager(page),"");
  await assert.rejects(readMaterials(()=>({rows:[],offset:0})),/核对材料数量/);
});
