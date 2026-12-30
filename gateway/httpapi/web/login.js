import { newRequestID, randomHex, requestJSON } from "./http-client.js";

// Keep the supplied token and the idempotency key in one in-memory attempt.
// Retries after a lost response must not generate a second identity.
export function registration(mode) {
  const token = randomHex(24);
  const key = newRequestID();
  const join = mode === "join";
  return {
    token,
    async submit(name, code, signal) {
      const payload = { name: name.trim(), access_token: token };
      if (join) payload.code = code.trim();
      const { data } = await requestJSON(join ? "/api/join" : "/api/bootstrap", {
        method: "POST", headers: { "Idempotency-Key": key }, body: JSON.stringify(payload), signal,
      });
      if (!data.user?.id) throw new Error("未收到账号信息，请保留当前页面并重试。");
    },
  };
}

export async function copyField(input, status) {
  try {
    await navigator.clipboard.writeText(input.value);
    status.textContent = "已复制，请妥善保存。";
  } catch {
    input.type = "text";
    input.focus();
    input.select();
    status.textContent = "浏览器无法自动复制，已选中内容，请手动复制。";
  }
}

export async function mountLogin(root, { brand, mark, telegram, error, signal, onLogin, esc, icon }) {
  const header = `<div class="login-brand"><span class="brand-mark" aria-hidden="true">${esc(mark)}</span>${esc(brand)}</div>`;
  root.innerHTML = `<main class="connecting">${header}<p role="status">正在连接工作空间…</p></main>`;
  let setup = false;
  let viaTelegram = false;
  let unavailable = "";
  if (!error) {
    try {
      const { data } = await requestJSON("/api/bootstrap", { signal, timeoutMs: 5000 });
      setup = data.required === true;
      viaTelegram = data.via_telegram === true;
    } catch (err) {
      unavailable = err.message;
    }
  }
  if (signal.aborted) return;

  function show(mode, notice = "") {
    const join = mode === "join";
    const login = mode === "login";
    let attempt;
    if (!login) {
      try { attempt = registration(mode); }
      catch (err) { show("login", err.message); return; }
    }
    const title = login ? "欢迎回来" : join ? "加入团队" : "创建首位管理员";
    const hint = login && viaTelegram
      ? "此工作中心已指定管理员。请用指定账号私聊 Telegram 机器人，发送 /start 开通后用 /token new 获取登录凭据。"
      : login
      ? (telegram ? "Telegram 自动登录未成功，请使用个人访问令牌。" : `登录 ${esc(brand)}，继续你的工作。`)
      : join ? "请填写管理员发给你的一次性员工邀请码。" :
        "请由部署负责人完成工作空间的首次设置。";
    root.innerHTML = `<main class="login">
      <div class="login-art" aria-hidden="true"></div>
      ${header}
      <section class="login-body" aria-labelledby="login-title">
      <h1 id="login-title">${title}</h1><p>${hint}</p>
      <form class="login-form" method="post">
        ${login ? `<div class="login-field">
          <label for="loginToken">访问令牌 <span>Access Token</span></label>
          <div class="login-input">
            ${icon("key")}
            <input id="loginToken" type="password" autocomplete="current-password" required placeholder="粘贴你的个人令牌" spellcheck="false" autocapitalize="none" autocorrect="off">
            <button type="button" id="revealToken" aria-controls="loginToken" aria-label="显示令牌">${icon("eye")}</button>
          </div>
        </div>` :
          `${join ? '<label>员工邀请码<input id="joinCode" required maxlength="64" autocomplete="off" spellcheck="false" placeholder="粘贴一次性邀请码"></label>' : ""}
          <label>你的姓名<input id="loginName" required maxlength="80" autocomplete="name" placeholder="团队中显示的姓名"></label>
          <div class="login-secret">
            <label for="newToken">你的访问令牌</label>
            <div class="secret-row">
              <input id="newToken" type="password" readonly autocomplete="off" spellcheck="false">
              <button class="btn" type="button" id="toggleToken" aria-controls="newToken">显示</button>
              <button class="btn" type="button" id="copyToken">复制</button>
            </div>
            <span class="login-note" role="status">请先复制并妥善保管令牌，退出后需要用它重新登录。</span>
          </div>
          <label class="login-check"><input id="tokenSaved" type="checkbox" required>我已保存访问令牌</label>`}
        <button type="submit" class="btn primary"><span>${login ? "登录" : join ? "加入并登录" : "创建并登录"}</span>${icon("arrow-right")}</button>
        <div class="error" role="alert">${esc(notice || unavailable)}</div>
      </form>
      <div class="login-links">
        ${login ? `<span>还没有账号？</span><button data-login-mode="${setup ? "setup" : "join"}">${setup ? "创建首位管理员" : "使用邀请码加入"}</button>` :
        '<span>已有账号？</span><button data-login-mode="login">直接登录</button>'}
        ${unavailable ? '<button class="btn" id="loginRetry">重新连接</button>' : ""}
      </div>
      ${login ? `<details class="login-help"><summary>${icon("help")}如何获取访问令牌？${icon("chevron-down")}</summary><p>首次加入时，请向管理员索取邀请码。已绑定 Telegram 的成员可私聊机器人，发送 <code>/token new</code> 并按提示确认。新令牌生效后，旧令牌会失效。</p></details>` : ""}
      </section>
      <div class="login-foot">${icon("shield-check")}仅在当前标签页保持登录</div>
    </main>`;
    const get = selector => root.querySelector(selector);
    const form = get(".login-form");
    const feedback = get(".error");
    const next = get("[data-login-mode]");
    next.onclick = () => show(next.dataset.loginMode);
    if (login) {
      const toggle = get("#revealToken");
      const field = get("#loginToken");
      toggle.onclick = () => {
        const reveal = field.type === "password";
        field.type = reveal ? "text" : "password";
        toggle.setAttribute("aria-label", reveal ? "隐藏令牌" : "显示令牌");
        toggle.innerHTML = icon(reveal ? "eye-off" : "eye");
      };
    }
    if (unavailable) get("#loginRetry").onclick = () => location.reload();
    if (attempt) {
      const field = get("#newToken");
      field.value = attempt.token;
      const toggle = get("#toggleToken");
      const update = () => { toggle.textContent = field.type === "text" ? "隐藏" : "显示"; };
      toggle.onclick = () => { field.type = field.type === "text" ? "password" : "text"; update(); };
      get("#copyToken").onclick = async () => {
        await copyField(field, get(".login-note"));
        update();
      };
    }
    if (!matchMedia("(pointer: coarse)").matches) get("input")?.focus({ preventScroll: true });
    form.onsubmit = async event => {
      event.preventDefault();
      if (form.getAttribute("aria-busy") === "true") return;
      const token = attempt?.token || get("#loginToken")?.value.trim();
      const name = get("#loginName")?.value.trim();
      const code = get("#joinCode")?.value.trim();
      if (!token || (attempt && !name) || (join && !code)) {
        feedback.textContent = "请填写完整信息。";
        return;
      }
      const submit = form.querySelector("[type=submit]");
      const buttonText = submit.querySelector("span");
      const label = buttonText.textContent;
      feedback.textContent = "";
      form.setAttribute("aria-busy", "true");
      buttonText.textContent = "正在连接…";
      next.disabled = submit.disabled = true;
      for (const input of form.querySelectorAll("input")) input.disabled = true;
      try {
        if (attempt) await attempt.submit(name, code, signal);
        if (!signal.aborted) await onLogin(token);
      } catch (err) {
        if (signal.aborted) return;
        if (!login && !join && err.status === 409) {
          setup = false;
          show("login", "管理员已创建，请用已有 Token 登录。");
          return;
        }
        feedback.textContent = err.message;
      } finally {
        form.setAttribute("aria-busy", "false");
        buttonText.textContent = label;
        next.disabled = submit.disabled = false;
        for (const input of form.querySelectorAll("input")) input.disabled = false;
      }
    };
  }
  show(setup ? "setup" : "login", error);
}
