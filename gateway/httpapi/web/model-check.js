// Only the server can associate a completed call with the model that actually ran.
export function latestObservation(owner) {
  const result = owner.modelObservation;
  if (result?.model !== owner.currentModel || !Number.isFinite(Date.parse(result?.checked_at))) return null;
  return result;
}

export function modelIndicator(owner) {
  if (!owner.me?.is_superadmin) return { color: "green", label: "控制台在线" };
  const result = latestObservation(owner);
  if (!result) return { color: "", label: owner.ops?.engine?.configured === false ? "AI 未配置" : "AI 未验证" };
  return result.ok ? { color: "green", label: "AI 最近成功" } : { color: "red", label: "AI 最近失败" };
}

export function privateRouteText(policy) {
  if (policy === "codex_first") return "已绑定成员的网页和 Telegram 私聊优先走 Codex，确认额度用完后改用 API。其他成员、群聊和后台调用使用 API。";
  if (policy === "api_model_override") return "当前模型使用 API。切回默认模型后，已绑定成员的私聊将恢复 Codex 优先。";
  return policy === "api" ? "当前使用 API。" : "";
}

export function modelReport(owner, { esc, fmtTime }, error = "") {
  if (error) return `<div class="result bad">${esc(error)}</div>`;
  if (owner.testingModel) return `<div class="result">正在等待模型响应，最多约 30 秒…</div>`;
  const result = latestObservation(owner);
  if (!result) return `<div class="result">服务启动后还没有该模型的调用记录。</div>`;
  const route = result.route === "codex" ? "Codex" : result.route === "api" ? "API" : "";
  const reason = new Map([["quota", "额度预检已满"], ["quota_retry", "额度复核已满"], ["model_override", "临时模型"]]).get(result.reason);
  const source = result.source === "test" ? "API 连接测试" :
    [route || "对话调用", reason, result.repair_route === "api" && "API 整理"].filter(Boolean).join(" · ");
  const duration = result.elapsed_ms > 0 ? ` · ${Number(result.elapsed_ms)} ms` : "";
  return `<div class="result ${result.ok ? "ok" : "bad"}">${source} · ${fmtTime(result.checked_at)}${duration}\n${esc(result.message)}</div>`;
}

export async function checkSavedModel(owner, api, refresh) {
  const model = owner.ai?.current_model;
  if (!owner.me?.is_superadmin || owner.testingModel || owner.savingModel || !model) return;
  owner.testingModel = true;
  let error = "";
  try {
    refresh();
    const result = await api("/api/admin/ai-settings/test", {
      method: "POST", body: JSON.stringify({ model }),
    });
    if (result.model !== model || typeof result.ok !== "boolean" || !Number.isFinite(Date.parse(result.checked_at))) {
      throw new Error("未能确认测试结果，请刷新查看。");
    }
    const last = latestObservation(owner);
    if (owner.currentModel === model && (!last || Date.parse(last.checked_at) <= Date.parse(result.checked_at))) {
      owner.modelObservation = result;
    }
  } catch (err) {
    error = err.message;
  } finally {
    owner.testingModel = false;
    if (!owner.session.signal.aborted) refresh(error);
  }
}

// A fresh HTTP heartbeat can be a polling Worker without a live WebSocket.
const connectionLabels = {
  disabled: "已停用", online: "在线", recent: "最近活跃", unbound: "待绑定",
  connecting: "待连接", unknown: "待接入", offline: "离线",
};

export function workerConnectionState(worker, now = Date.now()) {
  if (worker.status === "disabled") return "disabled";
  if (worker.online) return "online";
  if (worker.recently_active === true) return "recent";
  // A code can be pending alongside a working binding. Only use explicit hub evidence.
  if (!worker.last_seen) {
    if (worker.bound === false) return "unbound";
    if (worker.bound === true) return "connecting";
    return "unknown";
  }
  // Older hubs omit recently_active. Match User.WorkerRecentlyActive's window.
  const seen = Date.parse(worker.last_seen);
  return (worker.recently_active ?? (Math.abs(now - seen) < 90000)) ? "recent" : "offline";
}

export function workerConnection(worker, now = Date.now()) {
  return connectionLabels[workerConnectionState(worker, now)];
}

export function workerSummary(worker) {
  const cap = worker.capability || {};
  const meta = cap.Metadata || cap.metadata || {};
  const engine = cap.Engine || cap.engine || "";
  const mode = engine === "builtin" ? "central" : meta.model_source;
  const source = mode === "central" ? "中枢" : mode === "local" ? "本地" : "";
  const engines = { builtin: "内置智能体", codex: "Codex", claude: "Claude", dsh: "DeepSeek Harness" };
  const label = Object.hasOwn(engines, engine) ? engines[engine] : engine;
  const installed = Array.isArray(meta.installed_engines)
    ? Object.keys(engines).filter(key => key !== "builtin" && meta.installed_engines.includes(key)).map(key => engines[key])
    : null;
  const platform = [cap.OS || cap.os, cap.Arch || cap.arch].filter(Boolean).join(" / ");
  const activity = worker.activity;
  const queue = [["claimed", "已领取"], ["queued", "排队"], ["retrying", "待重试"], ["paused", "已暂停派发"], ["awaiting_input", "待补充"]]
    .filter(([key]) => activity?.[key] > 0)
    .map(([key, name]) => `${name} ${Number(activity[key])}`).join(" · ");
  const upgrade = worker.status !== "disabled" && worker.requires_upgrade === true;
  const connectionState = workerConnectionState(worker);
  const connection = connectionLabels[connectionState];
  const active = connectionState === "online" || connectionState === "recent";
  const waiting = !active && ["claimed", "queued", "retrying"].some(key => activity?.[key] > 0);
  const needsAttention = connectionState === "offline" || upgrade || waiting;
  return { label, installed, source, sourceMode: mode, connectionState, version: meta.worker_version, platform, upgrade, active, connection, queue, waiting, needsAttention,
    caption: [upgrade ? (active ? "需更新客户端" : "上次上报需更新") : "", queue, [label, source].filter(Boolean).join(" · "),
      worker.admin ? "管理员" : "", worker.binding_expires_at ? "可查看绑定码" : "", `#${worker.id}`] };
}

export function workerDiagnostics(worker, routes, { esc, fmtTime }) {
  const s = workerSummary(worker);
  const model = routes?.builtin?.model;
  const a = worker.activity;
  const last = a?.last_model && fmtTime(a.last_usage_at);
  const rows = [
    ["绑定状态", worker.status === "disabled" || typeof worker.bound !== "boolean" ? "" : worker.bound ? "已绑定" : "未绑定"],
    [!s.active && s.label ? "上次上报引擎" : "执行引擎", s.label || "尚未上报"],
    [s.active ? "检测到的程序" : "上次检测到的程序", s.installed && (s.installed.join("、") || "未找到已支持的外部程序")],
    ["执行模型", s.sourceMode === "central" ? [s.source, model].filter(Boolean).join(" · ") :
      s.sourceMode === "local" ? "由工作机本地 CLI 选择" : ""],
    ["独立验收", model ? `中枢 · ${model}` : ""],
    ["上次中枢调用", a ? last ? `${a.last_model} · ${last}` : "近 30 天无用量记录" : ""],
    ["当前队列", a ? s.queue || "暂无待处理执行" : ""],
    ["工作机", s.platform],
    [s.active ? "客户端版本" : "上次上报版本", s.version || (s.label ? "未上报" : "")],
  ];
  let hint = s.waiting ? "有任务等待这台工作机，请检查派发情况或改派。" : "";
  const unbound = worker.bound === false && !s.active;
  const checkService = !unbound && (s.connectionState === "connecting" || s.connectionState === "offline");
  if (unbound && worker.status !== "disabled") {
    hint += worker.binding_expires_at ? "请点「查看绑定码」，在指定工作机上完成绑定并启动客户端。" :
      "当前没有有效绑定。请在指定工作机上使用有效绑定码接入。若已过期或遗失，可在对话中申请补发。";
  } else if (s.connectionState === "connecting") {
    hint += "已绑定，尚未收到首次心跳。请检查客户端是否已启动、能否连接中枢。";
  } else if (s.connectionState === "unknown") {
    hint += worker.binding_expires_at ? "请在工作机完成首次绑定，再运行客户端。" :
      "尚未收到首次心跳。请确认绑定情况，已绑定的工作机请检查客户端是否启动。";
  } else if (s.connectionState === "offline") {
    hint += worker.bound ? "工作机离线，已有绑定。请先在原工作机检查网络和客户端运行状态。" :
      "工作机离线，请检查连接和服务状态。";
  }
  if (s.upgrade) {
    hint += "上次上报的客户端不支持当前模型所需的 Responses。" +
      (unbound ? "请使用新版客户端接入。" : "请保留原绑定，更新客户端并重启。");
    hint += s.active ? "普通命令仍可领取。" : "重新连接后才能确认新版本和能力。";
  } else if (s.active && routes?.builtin?.configured === false) {
    hint += "独立验收通道未就绪，请检查中枢模型配置。";
  }
  const checks = [];
  if (checkService || (s.upgrade && !unbound)) checks.push("检查配置 <code>nbco-worker doctor</code>");
  if (checkService) checks.push("若已安装系统服务，检查运行状态 <code>nbco-worker service-status</code>");
  return `<dl class="kv">${rows.filter(([, value]) => value).map(([name, value]) =>
    `<dt>${name}</dt><dd>${esc(value)}</dd>`).join("")}</dl>
    ${s.installed?.length ? '<p class="form-hint">程序检测不验证登录。切换执行引擎需要在工作机上配置并重启。</p>' : ""}
    ${last ? '<p class="form-hint">中枢用量包含独立验收，不包含本地 CLI 的模型调用。</p>' : ""}
    ${hint ? `<div class="result">${[esc(hint), ...checks].join("<br>")}</div>` : ""}`;
}

export function workerRoutes(routes, esc) {
  if (!routes) return "";
  const sameReason = routes.builtin && routes.codex && !routes.builtin.configured &&
    !routes.codex.configured && routes.builtin.detail === routes.codex.detail;
  const names = sameReason ? [["builtin", "中枢模型通道"]] :
    [["builtin", "内置智能体"], ["codex", "Codex 中枢模式"]];
  const rows = names.filter(([key]) => routes[key]).map(([key, label]) => {
    const route = routes[key];
    const status = route.configured ? "已配置" : "未就绪";
    return `<dt>${label}</dt><dd><span class="pill ${route.configured ? "" : "amber"}">${status}</span> ${esc(route.detail || "")}</dd>`;
  });
  const model = routes.builtin?.model || routes.codex?.model;
  if (model) rows.unshift(`<dt>中枢当前模型</dt><dd><strong>${esc(model)}</strong></dd>`);
  return rows.length ? `<dl class="kv worker-routes">${rows.join("")}</dl>` : "";
}
