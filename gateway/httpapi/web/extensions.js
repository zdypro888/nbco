import { openForm, formBusy } from "./team.js";

const base = "/api/me/programs";
const stages = { pending:"待试跑", tested:"待发布", rejected:"已退回", withdrawn:"已撤回", published:"已发布", superseded:"旧版本", stopped:"已停用" };
const tabs = {mine:"我的工具", open:"待审核", history:"全部申请"};
const scope = "仅限选定成员在私聊使用，需有断网执行权限。只能读取使用者自己的文件，无法连接外部账号。";
const check = text => `<label class="ext-check"><input type="checkbox" name="confirmed" required>${text}</label>`;
const submit = (action,label,primary=false) => `<button class="btn ${primary?"primary":""}" type="submit" value="${action}">${label}</button>`;
const pretty = data => JSON.stringify(data,null,2);

// Bound diff cost for large pasted scripts. Show the entire changed region,
// including any unchanged lines inside it, and offer both complete definitions.
export function programDiff(oldText,newText) {
  if (oldText===newText) return "";
  const prior=oldText.split("\n"), next=newText.split("\n");
  let i=0, left=prior.length, right=next.length;
  while (i<left && i<right && prior[i]===next[i]) i++;
  while (left>i && right>i && prior[left-1]===next[right-1]) { left--; right--; }
  return [`第 ${i+1} 行起`,...prior.slice(i,left).map(x=>"- "+x),...next.slice(i,right).map(x=>"+ "+x)].join("\n");
}

function definition(d,prior,esc){
  const {source,...meta}=d;
  let changes="";
  if (prior) {
    const {source:old,...before}=prior;
    const diff=[programDiff(pretty(before),pretty(meta)),programDiff(old,source)].filter(Boolean).join("\n");
    changes=diff?`<details open><summary>与上次发布的差异</summary><pre>${esc(diff)}</pre></details>`:"<p>工具定义与上次发布相同。</p>";
  }
  return `<div class="ext-definition"><b>${esc(d.name)}</b><p>${esc(d.description)}</p>
    <small>${esc([d.runtime,...(d.packages||[])].join(" · "))}</small></div>
    <p class="ext-scope">${scope}</p>${changes}
    <details><summary>输入格式</summary><pre>${esc(pretty(d.schema))}</pre></details>
    <details ${prior?"":"open"}><summary>完整源码</summary><pre>${esc(d.source)}</pre></details>`;
}

function proposal({program:p,definition:d},esc){
  return `<h3>申请共享 · 个人版 v${p.version}</h3>${definition(d,null,esc)}
    ${p.ready?`<form><fieldset>
      <p>管理员会看到上面的定义和下面新填的模拟示例。系统不会附上你的文件、对话或历史运行结果。</p>
      <label class="field">模拟参数（JSON 对象）<textarea class="textarea eval-code" name="args" spellcheck="false" required maxlength="8192">{}</textarea></label>
      <label class="field">模拟 CSV（可选）<textarea class="textarea" name="sample" rows="3" maxlength="4096" placeholder="只放虚构资料，第一行可放列名"></textarea></label>
      <small>填写后会生成一份临时 sample.csv，自动设置 file_ids。请勿填写真实文件编号。</small>
      <label class="field">预期标准输出<textarea class="textarea" name="expected" rows="2" maxlength="2000" required placeholder="程序应打印的完整结果，忽略首尾空白"></textarea></label>
      ${check("我已检查源码和示例，确认不含私人资料、账号或密钥。")}
      ${submit("submit","提交给管理员",true)}
    </fieldset></form>`:"<p>请在私聊中请助手测试当前个人版本，通过后再来提交。</p>"}`;
}

function decision(action,label,content,primary=false){
  return `<form><fieldset>${content}${submit(action,label,primary)}</fieldset></form>`;
}

export function programReview({review:r,people=[],runtime,certified},test,{esc,me}){
  const open=r.status==="pending"||r.status==="tested";
  const owner=me.id===r.author_id, admin=me.is_superadmin;
  const example=r.example;
  const trial=test?`<section class="ext-test ${test.passed?"":"bad"}" role="status">
    <strong>${test.passed?"已通过模拟测试":"测试未通过，请核对实际结果"}</strong>
    <pre>${esc(test.output||"未打印内容")}</pre>
    ${test.files?.length?`<small>生成的文件未保存 · ${esc(test.files.join("，"))}</small>`:""}</section>`:"";
  return `<div><h3>${stages[r.status]} · #${r.id}</h3>
    <small>${esc(r.author)} · 个人版 v${r.version}</small></div>
    ${r.note?`<p>处理说明　${esc(r.note)}</p>`:""}${trial}
    ${definition(r.definition,r.prior,esc)}
    <details open><summary>模拟输入与预期输出</summary><pre>${esc(pretty(example.args))}</pre>
      ${example.sample?`<small>sample.csv</small><pre>${esc(example.sample)}</pre>`:""}
      <small>预期标准输出</small><pre>${esc(example.expected)}</pre></details>
    ${open && !r.current?"<p>作者已更新个人版。请撤回或退回此申请，再提交最新版本。</p>":""}
    ${open && !runtime?"<p>隔离运行环境尚未就绪。</p>":""}
    ${open && r.current && runtime && admin && certified?decision("publish","确认发布",
      `<h3>选择可用成员</h3><div class="ext-people">${people.map(p=>
        `<label class="ext-check"><input type="checkbox" name="member" value="${p.id}">${esc(p.name)} · #${p.id}</label>`).join("")}</div>
        ${check("我已核对代码、测试结果及名单。发布会替换上一版及其授权名单。")}`,true):""}
    ${open && r.current && runtime && admin?decision("test",certified?"重新试跑":"断网试跑",check("我已检查代码与脱敏示例，同意在隔离环境试跑。"),!certified):""}
    ${open && admin?`<details><summary>退回给作者</summary>${decision("reject","确认退回",
      '<label class="field">退回原因<textarea class="textarea" name="note" required maxlength="500"></textarea></label>')}</details>`:""}
    ${open && owner?decision("withdraw","撤回申请",check("撤回本次申请，不影响已发布版本。")):""}
    ${admin && r.status==="published"?`<p>指定成员　${(r.members||[]).map(id=>esc(people.find(p=>p.id===id)?.name||"当前不可用")+" #"+id).join("、")}</p>
       ${certified?"":"<p>运行环境已变，当前工具不可调用。请重新测试并送审。</p>"}
       ${decision("stop","停用此版本",check("确认停止所有指定成员的新调用。"))}`:""}`;
}

function list(data,mode,before,{esc,fmtTime}){
  const mine=mode==="mine";
  return `${!data.runtime?'<p>当前没有可用的断网执行环境，仍可查看记录或停用工具。</p>':""}
    ${data.available?.length?`<h3>我可以用的团队工具</h3>${data.available.map(x=>
      `<article class="ext-definition"><b>${esc(x.name)}</b><p>${esc(x.description)}</p></article>`).join("")}
      <small>可以在私聊中让助手调用，文件限本人所有。</small>`:""}
    ${mine?'<h3>个人脚本</h3><p>在私聊中请助手把重复操作保存为个人脚本并测试。选中下方工具即可准备共享。</p>':""}
    <div>${(data.items||[]).map(r=>`<button class="ext-row" type="button" data-view="${r.id}">
        <span><b>${esc(r.name)}</b><small>${mine?`v${r.version}`:esc(r.author)+" · "+esc(fmtTime(r.updated_at))}</small></span>
        <span>${mine?(r.ready?"准备共享":"需测试"):stages[r.status]} ›</span></button>`).join("")||
        `<p class="empty">${mine?"还没有个人脚本":mode==="open"?"没有待审核的申请":"暂无申请记录"}</p>`}</div>
    <div class="inline-actions">${before?'<button class="btn" data-page="0">返回首页</button>':""}
       ${data.before?`<button class="btn" data-page="${data.before}">下一页</button>`:""}</div>`;
}

const connectionsURL="/api/me/connections";
const effects={read:"只读",write:"写入",execute:"执行"};

export function connectionPanel(items,esc) {
  return `<p>账号和访问范围由管理员配置。断开只会停止 NBCO 以你的身份发起新调用，不影响同事或已开始的操作。如需撤销第三方平台授权，请在该平台管理。</p>
    ${items.map((v,i)=>{
      const status=!v.available?"当前不可用":v.enabled?"已连接":v.can_disconnect?"需重新确认":"未连接";
      const operations=(v.operations||[]).map(op=>`<li><code>${esc(op.name)}</code>
        <small>${effects[op.effect]||"未分类"} · ${op.approval?"逐次确认":op.effect==="read"?"读取无需逐次确认":"无需逐次确认，请核对"} · ${op.group?"允许群聊":"仅私聊"}</small></li>`).join("");
      return `<section class="ext-connection">
        <div><h3>${esc(v.name)} · ${status}</h3>
          <p>${!v.required?"已有授权":v.personal?"个人账号":"共用账号"}　${esc(v.account||"未标注账号")}</p>
          ${v.required?`<small>所需权限　${esc(v.required)}</small>`:""}</div>
        <p>${esc(v.access||"未提供访问说明，请向管理员核对。")}</p>
        ${operations?`<details ${v.enabled?"":"open"}><summary>允许的操作 · ${v.operations.length}</summary><ul>${operations}</ul></details>`:""}
        ${v.available&&!v.enabled?decision("connect","允许此连接",
          `<input type="hidden" name="index" value="${i}">${check("我已核对账号及上述操作，允许助手按该范围调用。")}`,true):""}
        ${v.can_disconnect?decision("disconnect","断开连接",
          `<input type="hidden" name="index" value="${i}">${check("停止我的后续调用。")}`):""}
      </section>`;
    }).join("")||'<p class="empty">暂无可用连接。</p>'}`;
}

export function openExtensions(ui) {
  const {me,esc,api,signal}=ui;
  const dialog=openForm("工具与连接",`<div class="ext-nav"></div><div class="ext-view"></div><div role="alert" class="form-error"></div>`,signal);
  dialog.classList.add("ext-dialog");
  const nav=dialog.querySelector(".ext-nav"), view=dialog.querySelector(".ext-view"), error=dialog.querySelector("[role=alert]");
  const pages={...(me.can_review_programs?tabs:{}),...(me.has_connections?{connections:"外部账号"}:{})};
  let mode=!me.can_review_programs?"connections":me.is_superadmin?"open":"mine", before=0, data, busy=false;
  const active=()=>dialog.open && !signal.aborted;
  async function load(id=0,test=null){
    const url=id?(mode==="mine"?`?preview=${id}`:`/${id}`):`?mode=${mode}${before?"&before="+before:""}`;
    data=await api(mode==="connections"?connectionsURL:base+url,{signal,quiet:true});
    if(!active())return;
    nav.innerHTML=id?'<button class="btn" data-back>‹ 返回列表</button>':
      Object.entries(pages).map(([key,title])=>`<button aria-pressed="${key===mode}" data-tab="${key}">${title}</button>`).join("");
    view.innerHTML=mode==="connections"?connectionPanel(data.connections,esc):!id?list(data,mode,before,ui):mode==="mine"?proposal(data,esc):programReview(data,test,ui);
    dialog.scrollTop=0;
  }
  async function run(action){
    if(busy || !active())return;
    busy=true;error.textContent="";formBusy(dialog,true);
    try { await action(); }
    catch(err){
      if(active()){
        error.textContent=err.message;
        if(err.status===409 || !data){
          const refresh=document.createElement("button");
          refresh.textContent="刷新列表";
          refresh.className="btn";
          refresh.dataset.page="0";
          error.append(" ",refresh);
        }
        error.scrollIntoView({block:"nearest"});
      }
    } finally {busy=false;if(active())formBusy(dialog,false);}
  }
  dialog.addEventListener("click",e=>{
    const b=e.target.closest("button")?.dataset;
    if(!b || busy)return;
    if(b.tab){mode=b.tab;before=0;}
    else if("page" in b)before=Number(b.page);
    else if(!b.view && !("back" in b))return;
    void run(()=>load(Number(b.view)||0));
  });
  view.onsubmit=e=>{
    e.preventDefault();
    const action=e.submitter?.value;
    if(!action || busy)return;
    const fields=new FormData(e.target);
    void run(async()=>{
      let body={confirmed:fields.has("confirmed")}, url=base;
      if(mode==="connections"){
        const item=data.connections[Number(fields.get("index"))];
        await api(connectionsURL,{method:"POST",quiet:true,body:JSON.stringify({...body,name:item.name,
          revision:item.revision,enable:action==="connect",preview:item.preview})});
        if(active())await load();
        return;
      }
      if(action==="submit"){
        let args;
        try {args=JSON.parse(fields.get("args"));} catch {throw new Error("请填写有效的 JSON 参数对象。");}
        body={...body,id:data.program.id,version:data.program.version,example:{args,sample:fields.get("sample"),expected:fields.get("expected")}};
      }else{
        const members=fields.getAll("member").map(Number);
        if(action==="publish"&&!members.length)throw new Error("请至少选择一位成员。");
        body={action,revision:data.review.revision,members,note:fields.get("note")?.trim()||"",confirmed:action==="reject"||body.confirmed};
        url+="/"+data.review.id;
      }
      const result=await api(url,{method:"POST",body:JSON.stringify(body),quiet:true});
      if(!active())return;
      if(action==="submit"){mode="open";before=0;}
      await load(result.id,result.test);
    });
  };
  void run(()=>load());
}
