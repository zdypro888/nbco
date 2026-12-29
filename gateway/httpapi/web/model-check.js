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

export function modelReport(owner, { esc, fmtTime }, error = "") {
  if (error) return `<div class="result bad">${esc(error)}</div>`;
  if (owner.testingModel) return `<div class="result">正在等待模型响应，最多约 30 秒…</div>`;
  const result = latestObservation(owner);
  if (!result) return `<div class="result">服务启动后还没有该模型的调用记录。</div>`;
  const source = result.source === "test" ? "连接测试" : "对话调用";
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
export function workerConnection(worker, now = Date.now()) {
  if (worker.status === "disabled") return "已停用";
  if (worker.online) return "在线";
  const seen = Date.parse(worker.last_seen);
  if (!Number.isFinite(seen)) return "尚未连接";
  return Math.abs(now - seen) < 60000 ? "最近活跃" : "离线";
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
  return rows.length ? `<dl class="kv worker-routes">${rows.join("")}</dl>` : "";
}
