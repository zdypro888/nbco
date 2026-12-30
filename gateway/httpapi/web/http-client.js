// Session state is scoped to this tab. A login in a different tab must not
// silently replace the user behind the current tab's in-progress forms.
export function sessionTokenStore() {
  let current = "";
  try { current = sessionStorage.getItem("nbco_token") || ""; } catch { /* private WebView */ }
  if (!current) {
    try { current = localStorage.getItem("nbco_token") || ""; } catch { /* legacy login */ }
  }
  return {
    get token() { return current; },
    set token(value) {
      current = value || "";
      try {
        if (current) sessionStorage.setItem("nbco_token", current);
        else sessionStorage.removeItem("nbco_token");
      } catch { /* Memory-only login still works. */ }
      try { localStorage.removeItem("nbco_token"); } catch { /* legacy login */ }
    },
  };
}

export function randomHex(length) {
  if (!globalThis.crypto?.getRandomValues) throw new Error("当前浏览器不能生成安全随机数，请换用新版浏览器。");
  return Array.from(globalThis.crypto.getRandomValues(new Uint8Array(length)), b => b.toString(16).padStart(2, "0")).join("");
}

export function newRequestID() {
  return globalThis.crypto?.randomUUID?.() || "web-" + randomHex(16);
}

function canReplay(path) {
  return ["/api/bootstrap", "/api/join", "/api/inbox/read", "/api/admin/ai-settings/test", "/api/assistant/new-topic",
    "/api/files", "/api/admin/workflows/start", "/api/admin/evals/run"].includes(path) ||
    path.startsWith("/api/tools/");
}

function requestTimeout(path, read) {
  if (read) return 20000;
  if (path === "/api/tools/record_expense") return 180000;
  if (["/api/files", "/api/admin/evals/run", "/api/admin/maintenance"].includes(path)) return 600000;
  return 60000;
}

// Retry transport failures only for operations with a durable receipt.
// The caller owns the key when a user can retry an interrupted submission.
export async function requestJSON(path, opts = {}) {
  const { signal, timeoutMs, ...options } = opts;
  const method = String(opts.method || "GET").toUpperCase();
  const read = method === "GET" || method === "HEAD";
  const headers = new Headers(opts.headers);
  if (!read && !headers.has("Idempotency-Key")) headers.set("Idempotency-Key", newRequestID());
  if (opts.body && !(opts.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  const controller = new AbortController();
  const cancel = () => controller.abort();
  signal?.addEventListener("abort", cancel, { once: true });
  const timer = setTimeout(cancel, timeoutMs ?? requestTimeout(path, read));
  try {
    for (let i = 0; ; i++) {
      if (signal?.aborted) throw new DOMException("页面已切换", "AbortError");
      let response, data;
      try {
        response = await fetch(path, { ...options, method, headers, signal: controller.signal, cache: "no-store", redirect: "error" });
        data = await response.json();
      } catch (err) {
        if (signal?.aborted) throw new DOMException("页面已切换", "AbortError");
        if (controller.signal.aborted) throw new Error(read ? "加载超时，请重试。" : "请求超时，请先刷新核对操作结果。", { cause: err });
        if (response && err instanceof SyntaxError) {
          if (response.ok) throw new Error("服务返回了无法识别的内容，请检查服务地址或反向代理。", { cause: err });
        } else {
          if (!i && method === "POST" && canReplay(path)) continue;
          throw new Error(read ? "无法连接服务，请检查网络后重试。" : "连接中断，请核对结果后再试。", { cause: err });
        }
      }
      if (signal?.aborted) throw new DOMException("页面已切换", "AbortError");
      if (!response.ok) {
        const message = response.status === 401 ? "登录凭据无效或已过期，请重新登录。" :
          data?.error || (response.status === 413 ? "文件过大，请检查上传限制。" : `服务请求失败（HTTP ${response.status}），请稍后重试。`);
        throw Object.assign(new Error(message), { status: response.status });
      }
      if (!data || typeof data !== "object") throw new Error("服务响应不完整，请刷新重试。");
      return { data, status: response.status };
    }
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", cancel);
  }
}
