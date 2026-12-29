import { newRequestID } from "./http-client.js";
import { copyField } from "./login.js";

const workerBuilds = [
  ["darwin-arm64", "macOS · Apple 芯片"], ["darwin-amd64", "macOS · Intel"],
  ["linux-amd64", "Linux · x64"], ["linux-arm64", "Linux · ARM64"],
  ["windows-amd64.exe", "Windows · x64"], ["windows-arm64.exe", "Windows · ARM64"],
];

export function workerDownloads(files, admin) {
  const rows = workerBuilds.map(([target, label]) => {
    const filename = `nbco-worker-${target}`;
    if (!Array.isArray(files) || !files.includes(filename)) return "";
    const url = `/downloads/worker/${filename}`;
    // Bypass copies cached before stable download URLs began sending no-store.
    return `<li><a href="${url}?download=1" download>${label}</a>
      <a href="${url}.sha256?download=1" aria-label="${label} 校验文件" download>SHA-256</a></li>`;
  }).join("");
  if (!rows) return admin
    ? `<p>中枢还没有可下载的客户端。用 Compose 启动时可叠加 <code>docker-compose.workers.yml</code> 并重新构建。已有客户端可以直接绑定。</p>`
    : "<p>请向管理员获取工作机客户端。</p>";
  return `<ul class="worker-downloads">${rows}</ul>`;
}

export async function requestWorkerBinding(workerID, api, signal) {
  if (!Number.isSafeInteger(workerID) || workerID <= 0) throw new Error("请重新选择 AI 员工。");
  const result = await api(`/api/admin/workers/${workerID}/binding-code`, { method: "POST", signal, quiet: true });
  if (result.worker_id !== workerID || !/^wbc_[a-f0-9]{24}$/.test(result.code) || !Number.isFinite(Date.parse(result.expires_at))) {
    throw new Error("绑定信息不完整，请刷新后重试。");
  }
  return result;
}

// Keep the code in this dialog only. Never attach it to the Worker list,
// assistant history, URL, tool logs or persisted form state.
export async function showWorkerBinding(worker, api, signal, fmtTime) {
  const dialog = openForm(`${worker.name} 的一次性绑定码`,
    '<div role="status" class="form-hint">正在核对绑定状态…</div>', signal);
  const body = dialog.querySelector(".dialog-body");
  try {
    const { code, expires_at } = await requestWorkerBinding(worker.id, api, signal);
    if (!dialog.open || signal.aborted) return;
    body.innerHTML = `<div class="invite-ready">
      <p>只在这台工作机的绑定提示中输入。请勿发回对话或写入命令。</p>
      <input aria-label="一次性绑定码" class="input" readonly autocomplete="off" spellcheck="false">
      <button class="btn primary" type="button">复制绑定码</button>
      <span role="status" class="form-hint"></span>
      <span class="form-hint">窗口将在 60 秒后关闭。兑换前可以再次查看。</span>
    </div>`;
    const input = body.querySelector("input");
    input.value = code;
    const status = body.querySelector("[role=status]");
    status.textContent = `有效期至 ${fmtTime(expires_at)}，只能兑换一次。`;
    const copy = body.querySelector("button");
    copy.onclick = () => copyField(input, status);
    copy.focus();
    const timer = setTimeout(() => dialog.close(), 60000);
    dialog.addEventListener("close", () => {
      clearTimeout(timer);
      input.value = "";
    }, { once: true });
  } catch (err) {
    if (!signal.aborted && dialog.open) body.textContent = err.message;
  }
}

// Per-form identity. A transport error leaves the request replayable, while
// changing input or receiving a definitive result starts a fresh action.
export function formTool(invoke) {
  let previous;
  return async (tool, args) => {
    const input = JSON.stringify([tool, args]);
    if (previous?.input !== input) previous = { input, key: newRequestID() };
    const result = await invoke(tool, args, previous.key);
    previous = null;
    if (result.status !== "succeeded") {
      throw Object.assign(new Error(result.result || "未确认操作结果，请刷新后核对。"), { type: result.error_type });
    }
    return result;
  };
}

export function openForm(title, html, signal) {
  const dialog = document.createElement("dialog");
  dialog.className = "action-dialog";
  dialog.setAttribute("aria-labelledby", "action-heading");
  dialog.innerHTML = `<header><h2 id="action-heading"></h2>
    <button class="btn subtle" type="button" data-close>关闭</button></header>
    <div class="dialog-body">${html}</div>`;
  dialog.querySelector("h2").textContent = title;
  const close = () => dialog.close();
  dialog.querySelector("[data-close]").onclick = close;
  signal.addEventListener("abort", close, { once: true });
  dialog.addEventListener("close", () => {
    signal.removeEventListener("abort", close);
    dialog.remove();
  }, { once: true });
  dialog.addEventListener("cancel", event => {
    if (dialog.getAttribute("aria-busy") === "true") event.preventDefault();
  });
  document.body.append(dialog);
  dialog.showModal();
  return dialog;
}

export function formBusy(dialog, busy) {
  dialog.setAttribute("aria-busy", String(busy));
  dialog.querySelector("[data-close]").disabled = busy;
  const fieldset = dialog.querySelector("fieldset");
  if (fieldset) fieldset.disabled = busy;
}

export function inviteMember(invoke, signal, fmtTime) {
  const send = formTool(invoke);
  const dialog = openForm("邀请成员", `
    <form>
      <fieldset>
        <p>生成一个 24 小时有效的一次性邀请码，交给新成员在登录页使用。</p>
        <label class="field">姓名<input class="input" name="name" required autofocus autocomplete="off" maxlength="80" placeholder="新成员的姓名"></label>
        <label class="field">职位（可选）<input class="input" name="role" maxlength="80" placeholder="例如产品经理"></label>
        <span class="form-hint">职位用于展示，不会授予系统权限。</span>
        <div class="form-error" role="alert"></div>
        <button class="btn primary" type="submit">生成邀请码</button>
      </fieldset>
    </form>`, signal);
  const form = dialog.querySelector("form");
  form.onsubmit = async event => {
    event.preventDefault();
    if (form.querySelector("fieldset").disabled) return;
    const feedback = form.querySelector("[role=alert]");
    const values = new FormData(form);
    const name = values.get("name").trim();
    if (!name) {
      feedback.textContent = "请填写成员姓名。";
      return;
    }
    formBusy(dialog, true);
    feedback.textContent = "";
    const button = form.querySelector("[type=submit]");
    button.textContent = "正在生成…";
    try {
      const { data } = await send("invite_employee", { name, role: values.get("role").trim(), ttl_hours: 24 });
      if (!dialog.open) return;
      if (!data?.invite_code) throw new Error("未收到邀请码，请检查服务端版本或权限。");
      const body = dialog.querySelector(".dialog-body");
      body.innerHTML = `<div class="invite-ready">
        <strong></strong><p>请将邀请码通过私密渠道交给本人。新成员在本站登录页选择「使用邀请码加入」，也可在 Telegram 私聊机器人使用。</p>
        <div class="secret-row"><input aria-label="一次性邀请码" class="input" autocomplete="off" readonly spellcheck="false">
          <button type="button" class="btn primary">复制邀请码</button></div>
        <span role="status" class="form-hint"></span>
      </div>`;
      body.querySelector("strong").textContent = `${name} 的邀请码已生成`;
      const code = body.querySelector("input");
      code.value = data.invite_code;
      const status = body.querySelector("[role=status]");
      status.textContent = `有效期至 ${fmtTime(data.expires_at)}，仅可使用一次。`;
      const copy = body.querySelector("button");
      copy.onclick = () => copyField(code, status);
      copy.focus();
    } catch (err) {
      feedback.textContent = err.message;
    } finally {
      formBusy(dialog, false);
      button.textContent = "生成邀请码";
    }
  };
}
