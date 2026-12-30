const names={input:"等补充",dependency:"等前置",review:"等验收"};
const size=5;

export function waitTime(seconds) {
  if(seconds==null)return "起点未知";
  const minutes=Math.floor(seconds/60),hours=Math.floor(minutes/60);
  if(hours>=24)return Math.floor(hours/24)+" 天 "+hours%24+" 小时";
  if(hours)return hours+" 小时 "+minutes%60+" 分";
  return minutes?minutes+" 分钟":"不足 1 分钟";
}

export function waitRows(report,offset,{esc,fmtTime}) {
  const {total,days,items,stages}=report;
  if(!total&&!stages.some(s=>s.ended))return "";
  const link=t=>`<button class="text-link" data-task="${Number(t.id)}">#${Number(t.id)} ${esc(t.title)}</button>`;
  const action=t=>esc([...(t.actors||[]),t.action].join(" · "));
  const info=t=>`${t.deadline?" · 截止 "+esc(fmtTime(t.deadline)):""}`;
  function row(w) {
    const t=w.current;
    const next=w.upstream[0];
    return `<article class="wait-item">
      <div><span class="wait-stage">${names[w.stage]}</span> ${link(w)}<b>${waitTime(w.seconds)}</b></div>
      <p>${w.stage==="dependency" && next?`先处理 ${link(next)} · ${action(next)}`:action(t)}
        ${info(t)}${w.returns?" · 退回 "+w.returns+" 次":""}</p>
      ${w.blocking>1?`<details><summary>全部前置 · ${w.blocking} 项</summary>
        ${w.upstream.map(u=>`<p>${link(u)} ${action(u)}${info(u)}</p>`).join("")}
        ${w.blocking>w.upstream.length?"仅显示前 10 项":""}</details>`:""}
      ${w.affected?`<details><summary>直接影响 ${w.affected} 项交付</summary>
        ${w.downstream.map(d=>`<p>${link(d)} · ${esc(d.assignee)}${info(d)}</p>`).join("")}
        ${w.affected>w.downstream.length?"仅显示前 10 项":""}</details>`:""}
    </article>`;
  }
  const stats=stages.map(s=>{
    const n=s.open+s.ended-s.unknown;
    if(!n&&!s.unknown)return "";
    return `<div><strong>${names[s.stage]}</strong> · ${s.open} 进行中 · ${s.ended} 已结束
      ${s.unknown?" · "+s.unknown+" 段起点未知":""}
      ${n?`<p>可计时 ${n} 段，共 ${waitTime(s.window_seconds)}。最长 ${link(s.longest)} ${waitTime(s.longest.window_seconds)}${s.longest.end?"（已结束）":""}</p>`:""}
    </div>`;
  }).join("");
  return `<div class="section-head"><h2>团队等待</h2><span class="count">${total}</span>
    <span class="spacer"></span><button class="text-link" data-sync>刷新</button></div>
    ${items.map(row).join("")}
    ${total>size?`<div class="day-pager"><button class="text-link" data-offset="${offset-size}" ${offset?"":"disabled"}>上一页</button>
      ${1+offset/size} / ${Math.ceil(total/size)}
      <button class="text-link" data-offset="${offset+size}" ${offset+size>=total?"disabled":""}>下一页</button></div>`:""}
    <details class="wait-stats" ${!total?"open":""}><summary>近 ${days} 天各阶段耗时</summary>
      <p>按等待区间统计，退回重提分段计时。只统计周期内可确认的时间，不代表工时。</p>
      ${stats}
      <div>${[7,30,90].map(d=>`<button class="text-link" data-days="${d}" aria-pressed="${d===days}">近 ${d} 天</button>`).join("")}</div>
    </details>`;
}

export function mountWaits(root,signal,ui) {
  if(!root)return;
  let days=7,offset=0,seq=0;
  async function load(){
    const current=++seq;
    const expanded=root.querySelector(".wait-stats")?.open;
    try{
      const data=await ui.api("/api/admin/task-waits?days="+days+"&offset="+offset,{quiet:true,signal});
      if(current!==seq||signal.aborted||!root.isConnected)return;
      if(!data.items.length&&offset){offset=0;return load();}
      root.innerHTML=waitRows(data,offset,ui);
      root.hidden=!root.innerHTML;
      if(expanded&&!root.hidden)root.querySelector(".wait-stats").open=true;
    }catch{
      if(signal.aborted||current!==seq)return;
      root.hidden=false;
      root.innerHTML='<button class="text-link" data-sync>重新读取团队等待</button>';
    }
  }
  root.onclick=event=>{
    const b=event.target.closest("button");
    if(!b||signal.aborted)return;
    const d=b.dataset;
    if(d.task)return ui.open(Number(d.task));
    if(d.days){days=Number(d.days);offset=0;}
    if(d.offset!=null)offset=Number(d.offset);
    void load();
  };
  void load();
}
