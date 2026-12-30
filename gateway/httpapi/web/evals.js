import { openForm, formBusy, formTool } from "./team.js";

const roles={employee:"员工",finance:"财务复核人",admin:"管理员"};
const channels={api:"工作台",telegram:"Telegram 私聊","telegram:group:eval":"模拟群聊"};
const states={entries:"费用笔数",posted_minor:"实付（分）",pending:"待核对",proof_parent:"凭据归属",proofs:"凭据数",
  posted:"已入账",returns:"退回次数",exports:"导出次数",exported_minor:"导出实付（分）",tasks:"任务数",dispatches:"派发次数",assignee:"经办人",project:"项目"};
const resultLabels={passed:"通过",failed:"未通过",error:"未完成"};
const outcomes={no_result:"未返回结果",tool_handler_error:"工具执行失败",answered_without_tool:"需要执行但没有调用工具"};
const badge=r=>`<span class="pill ${r.status==="passed"?"green":"red"}">${resultLabels[r.status]||"未完成"}</span>`;
const action=(what,id,label,disabled=false)=>`<button type="button" class="btn" data-eval="${what}" data-id="${Number(id)}" ${disabled?"disabled":""}>${label}</button>`;

export function runSummary(r){
  const d=r.details||{};
  return {tokens:(d.input_tokens||0)+(d.output_tokens||0),questions:d.question_turns||0,ms:d.duration_ms||0};
}

function compareText(r,base){
  if(!base||base.case_id!==r.case_id)return "";
  const l=runSummary(base),a=runSummary(r);
  const diff=(n,k)=>k+(n>0?" +":" ")+n.toLocaleString();
  return `<p class="eval-diff">对照基准 #${base.id} · ${resultLabels[base.status]} → ${resultLabels[r.status]}
    · ${diff(a.questions-l.questions,"追问轮次")} · ${diff(a.ms-l.ms,"毫秒")} · ${diff(a.tokens-l.tokens,"Token")}</p>`;
}

function runRow(r,byID,canCopy,{esc,fmtTime}){
  const d=r.details||{},s=runSummary(r);
  const steps=d.turns||[];
  const problems=d.error||(d.failures||[]).join(" / ");
  return `<article class="eval-result">
    <div class="learning-meta">${badge(r)} <strong>${esc(r.case_name)}</strong>
      ${d.variant==="candidate"?"候选"+(d.with_guidance?" · 含试用经验":""):"基准"} · ${esc(d.model||"默认模型")} · #${r.id} · ${esc(fmtTime(r.created_at))}</div>
    <div class="learning-counts">${steps.length||1} 轮 · ${s.questions} 轮含追问 · ${s.ms.toLocaleString()} 毫秒 · ${s.tokens.toLocaleString()} Token
      <small>输入 ${d.input_tokens||0} / 输出 ${d.output_tokens||0}</small></div>
    ${compareText(r,byID.get(d.baseline_id))}
    ${problems?`<p class="form-error">${esc(problems)}</p>`:""}
    <details><summary>查看每轮结果</summary>
      ${steps.map((x,i)=>`<div class="eval-step"><strong>${i+1} · ${roles[x.role]||"用户"} · ${channels[x.channel]||"工作台"}</strong>
        <p>${esc((x.tool_calls||[]).join(" → ")||"无工具调用")} · ${x.duration_ms} 毫秒</p>
        ${x.state?`<p>${Object.entries(x.state).map(([k,v])=>esc(states[k]||k)+" "+esc(v)).join(" · ")}</p>`:""}
        <p>${esc(x.output)}</p></div>`).join("")||`<p>${esc(r.output||d.error||"未返回内容")}</p>`}
      ${canCopy?action("copy",r.case_id,"复制案例并调整"):""}
    </details>
  </article>`;
}

export function evalPanel(data,busy,ui){
  const {esc,fmtTime,queueSection}=ui;
  const cases=data?.cases||[],runs=data?.runs||[],seeds=data?.seeds||[];
  const enabled=cases.filter(c=>c.enabled);
  const byID=new Map(runs.map(r=>[r.id,r]));
  const rows=cases.map(c=>{
    const turns=1+(c.assertions?.turns?.length||0);
    const last=runs.find(r=>r.case_id===c.id&&r.details?.variant!=="candidate");
    return `<div class="learning-row">
      <div class="learning-copy">
        <div class="learning-meta">#${c.id} · ${turns} 轮 · ${channels[c.channel]||"其他"} · ${c.enabled?"已启用":"未启用"} ${last?badge(last):""}</div>
        <h3>${esc(c.name)}</h3>
        <small>${esc(c.user_input.slice(0,90))}${c.user_input.length>90?"…":""}</small>
      </div>
      <div class="eval-actions">${action("review",c.id,c.enabled?"查看":"审核",busy)}${action("copy",c.id,"复制",busy)}
        ${c.enabled?action("compare",c.id,"对照",busy)+action("run",c.id,"运行",busy):""}</div></div>`;
  }).join("");
  const failures=seeds.length?`<details class="eval-seeds"><summary>从近期未完成的操作起草 · ${seeds.length}</summary>
    <p>只显示时间、结果和预期工具。请自行编写合成示例，不会复制对话内容。</p>
    ${seeds.map(x=>`<div class="learning-row"><div class="learning-copy">${esc(fmtTime(x.at))} · ${outcomes[x.outcome]||"待核查"}<br>${esc((x.expected_tools||[]).join("、"))}</div>${action("seed",x.id,"起草案例",busy)}</div>`).join("")}
    </details>`:"";
  return queueSection("模型行为评测",cases.length,
    `<div class="eval-panel"><p>使用模拟账号和工具。运行会消耗所选模型的用量，业务数据不会改变。</p>
     ${failures}${rows||'<div class="empty">暂无评测案例。</div>'}</div>`,
    action("new",0,"新建案例",busy)+action("batch",0,"运行已启用案例"+(enabled.length>20?"（最近 20 条）":""),busy||!enabled.length))+
    queueSection("最近评测结果",runs.length,`<div class="eval-panel">${runs.map(r=>runRow(r,byID,cases.some(c=>c.id===r.case_id),ui)).join("")||'<div class="empty">还没有评测记录。</div>'}</div>`,"");
}

function form(title,content,label,ui,submit){
  const dialog=openForm(title,`<form><fieldset>${content}<div class="form-error" role="alert"></div>
    <div class="form-actions"><button class="btn primary" type="submit">${label}</button></div></fieldset></form>`,ui.signal);
  dialog.classList.add("eval-dialog");
  dialog.querySelector("form").onsubmit=async event=>{
    event.preventDefault();
    if(dialog.getAttribute("aria-busy")==="true")return;
    const data=new FormData(event.currentTarget);
    formBusy(dialog,true);
    try{
      const next=await submit(data);
      if(!ui.signal.aborted){dialog.close();next();}
    }catch(err){
      dialog.querySelector("[role=alert]").textContent=err.message;
      formBusy(dialog,false);
    }
  };
  return dialog;
}

function draft(c,seed,ui){
  const {esc}=ui;
  const send=formTool(ui.invoke);
  const assertions=c?.assertions||{role:"employee",required_tools:seed?.expected_tools||[],min_successful_tools:seed?.expected_tools?.length?1:0,turns:[]};
  const channel=c?.channel||seed?.channel||"api";
  form("新建评测草稿",`<label class="field">名称<input class="input" name="name" maxlength="100" required value="${esc(c?c.name+" · 修订版":"")}"></label>
    <label class="field">渠道<select class="select" name="channel">${Object.entries(channels).map(([v,l])=>`<option value="${v}" ${v===channel?"selected":""}>${l}</option>`).join("")}</select></label>
    <label class="field">第一轮示例<textarea class="textarea" name="input" maxlength="2500" required placeholder="用合成情境描述任务">${esc(c?.user_input||"")}</textarea></label>
    <label class="field">断言和后续轮次（JSON）<textarea class="textarea eval-code" spellcheck="false" name="config" required>${esc(JSON.stringify(assertions,null,2))}</textarea></label>
    <details><summary>如何写多轮评测</summary><p>首轮和后续轮次都可以填 required_tools、forbidden_tools、max_questions。后续轮次放入 turns 数组，合计最多 8 轮。内置费用和群聊案例可复制查看。</p>
    <pre>${esc(JSON.stringify({role:"employee",required_tools:["my_day"],turns:[{input:"只说第一项",no_tools:true}]},null,2))}</pre></details>
    <p>只使用虚构数据。请去掉真实姓名、联系方式、链接、凭据和业务原文。草稿需要审核后才能运行。</p>`,"保存草稿",ui,async d=>{
      let config;
      try{config=JSON.parse(d.get("config"));}catch{throw new Error("请检查 JSON 的括号、引号和逗号。");}
      await send("create_eval_case",{name:d.get("name").trim(),channel:d.get("channel"),user_input:d.get("input").trim(),assertions:config});
      return ()=>ui.done("草稿已保存，核对内容后可以启用。");
    });
}

async function compare(c,ui){
  const dialog=form("对照评测 · "+c.name,`<p>同一案例独立运行两次。先用当前模型，再试候选设置。结果不会更改线上模型或发布经验。</p>
    <label class="field">候选模型<select name="model" class="select"><option value="">沿用当前模型</option></select></label>
    <small data-model-status>正在加载可用模型…</small>
    <label class="field">试用经验<textarea name="guidance" class="textarea" maxlength="2500" placeholder="可以粘贴脱敏的处理方法，仅用于第二次演练"></textarea></label>
    <label><input type="checkbox" required> 我已核对内容可以交给所选模型处理。</label>`,
    "运行两组",ui,async d=>{
      const model=d.get("model"),guidance=d.get("guidance").trim();
      if(!model&&!guidance)throw new Error("请选择其他模型或填写试用经验。");
      return ()=>ui.run(c.id,{compare:true,model,guidance});
    });
  const status=dialog.querySelector("[data-model-status]");
  try{
    const data=await ui.api("/api/admin/ai-settings",{signal:ui.signal,quiet:true});
    for(const m of data.available_models||[])if(m!==data.current_model)dialog.querySelector("select").add(new Option(m,m));
    status.textContent="基准模型 · "+(data.current_model||"当前配置");
  }catch{status.textContent="暂时无法读取其他模型，可先对照不同经验。";}
}

export function evalAction(d,data,ui){
  const id=Number(d.id),c=data.cases?.find(x=>x.id===id);
  if(d.eval==="batch")return ui.run();
  if(d.eval==="new"||d.eval==="seed"||d.eval==="copy")return draft(c&&d.eval==="copy"?c:null,d.eval==="seed"?data.seeds.find(x=>x.id===id):null,ui);
  if(!c)return;
  if(d.eval==="compare")return void compare(c,ui);
  if(d.eval==="run")return ui.run(id);
  if(d.eval!=="review")return;
  const {esc}=ui;
  form("核对案例 · "+c.name,`<p>${esc(c.user_input)}</p><pre>${esc(JSON.stringify(c.assertions,null,2))}</pre>
    ${c.enabled?"停用后保留历史结果。":'<label><input type="checkbox" required> 我确认所有轮次均使用脱敏的合成内容，允许交给模型评测。</label>'}`,
    c.enabled?"停用":"启用评测",ui,async()=>{
      await ui.api(`/api/admin/evals/${id}/review`,{method:"POST",body:JSON.stringify({enable:!c.enabled,updated_at:c.updated_at,reviewed:!c.enabled})});
      return ()=>ui.done(c.enabled?"案例已停用。":"案例已启用。");
    });
}
