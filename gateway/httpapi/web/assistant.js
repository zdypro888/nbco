import { openForm, formBusy } from "./team.js";
import { newRequestID } from "./http-client.js";

// Both views use one SDK. Preserve a successfully loaded script if the
// stylesheet fails (and vice versa), and only retry the failed resource.
const resources = new Map();
const sdkVersion = "__IHTML_VERSION__";
function workspaceResource(module, kind) {
  const key = module + ":" + kind;
  if (resources.has(key)) return resources.get(key);
  const script = kind === "script";
  const loading = new Promise((resolve, reject) => {
    const tag = document.createElement(kind);
    const finish = success => {
      clearTimeout(timeout);
      tag.onload = tag.onerror = null;
      if (success) resolve();
      else {
        tag.remove();
        reject(new Error("工作台资源加载失败，请检查连接后重试。"));
      }
    };
    const timeout = setTimeout(() => finish(false), 15000);
    tag.onload = () => finish(!script || (window.ihtml?.version === sdkVersion &&
      (module === "chat" ? typeof window.ihtml.mountChat === "function" :
        window.ihtml.workspaceReady && typeof window.ihtml.mount === "function")));
    tag.onerror = () => finish(false);
    const url = `/ui/ihtml-${module}.${script ? "js" : "css"}?v=${sdkVersion}`;
    if (script) tag.src = url;
    else {
      tag.rel = "stylesheet";
      tag.href = url;
    }
    document.head.append(tag);
  });
  resources.set(key, loading);
  loading.catch(() => resources.delete(key));
  return loading;
}

export async function loadWorkspaceAssets(chatOnly = false) {
  const load = module => Promise.all([workspaceResource(module, "link"), workspaceResource(module, "script")]);
  await load("chat");
  if (!chatOnly) await load("workspace");
}

// Only completed question/answer pairs from the active topic are restored.
// The SDK accepts up to 512 KiB. Drop entire older pairs, never half a turn.
export function historyMessages(page) {
  const messages = [];
  const encoder = new TextEncoder();
  const pending = page.pending;
  let remaining = 500 * 1024;
  if (pending) {
    const content = pending.question;
    remaining -= encoder.encode(content).length;
    messages.push({ id: pending.message_id, role: "user", content, contentFormat: "text" });
  }
  for (const item of page.items) {
    if (item.session_id !== page.session_id) continue;
    remaining -= encoder.encode(item.question).length + encoder.encode(item.answer).length;
    if (remaining < 0 || messages.length > 98) break;
    // The SDK groups answers by flow. Anonymous messages can merge into
    // the same turn and put the latest answer under an earlier question.
    const flowId = `history-${item.id ?? messages.length}`;
    messages.unshift(
      { id: `${flowId}-q`, flowId, role: "user", content: item.question, contentFormat: "text" },
      { id: `${flowId}-a`, flowId, role: "assistant", content: item.answer, contentFormat: "markdown" },
    );
  }
  return messages;
}

export function historyRows(page, { esc, fmtTime }) {
  return page.items.map(item => `<details>
    <summary><span>${esc(item.question)}</span><small>${fmtTime(item.at)} · ${item.session_id === page.session_id ? "当前话题" : "以往话题"}</small></summary>
    <div class="question">${esc(item.question)}</div><div class="answer">${esc(item.answer)}</div>
  </details>`).join("");
}

export function showHistory(api, signal, view) {
  const dialog = openForm("对话记录", `
    <p class="form-hint">这里保留你在网页助手和动态工作台中已完成的问答。较长内容只显示开头，查看不会重新执行操作。</p>
    <div class="history-list"></div>
    <p role="status"></p>
    <button class="btn" type="button" data-more>查看更多</button>`, signal);
  const list = dialog.querySelector(".history-list");
  const status = dialog.querySelector('[role="status"]');
  const more = dialog.querySelector("[data-more]");
  let cursor = 0;
  more.onclick = async () => {
    if (more.disabled) return;
    more.disabled = true;
    status.textContent = "正在加载…";
    try {
      const page = await api("/api/assistant/history" + (cursor ? `?before=${cursor}` : ""));
      if (!dialog.open) return;
      list.insertAdjacentHTML("beforeend", historyRows(page, view));
      cursor = page.next_before;
      status.textContent = list.childElementCount ? "" : "还没有已完成的问答。";
      more.hidden = !cursor;
      more.textContent = "查看更多";
    } catch (err) {
      status.textContent = err.message;
      more.textContent = "重试";
    } finally {
      more.disabled = false;
    }
  };
  void more.onclick();
}

export async function newTopic(api, signal, onSwitched) {
  const dialog = openForm("开启新话题", `<form>
    <fieldset>
      <p>网页助手和动态工作台会一起开启新话题。旧问答保留在对话记录里，已保存的长期记忆不受影响。</p>
      <div class="result" role="status">正在检查当前话题…</div>
      <button class="btn primary" type="submit" disabled>确认开启</button>
    </fieldset>
  </form>`, signal);
  const form = dialog.querySelector("form");
  const submit = form.querySelector("button");
  const status = form.querySelector('[role="status"]');
  const key = newRequestID();
  try {
    const page = await api("/api/assistant/history");
    if (!dialog.open) return;
    if (page.pending) {
      status.textContent = "当前话题有待确认的操作。请返回对话，核对并确认或拒绝后再开启新话题。";
      submit.hidden = true;
      return;
    }
    if (!page.session_id || !page.through) {
      status.textContent = "当前已经是空话题，可以直接提问。";
      submit.hidden = true;
      return;
    }
    const last = page.items.find(item => item.session_id === page.session_id);
    status.textContent = last ? `当前话题最近的问题\n${last.question.slice(0, 140)}` : "当前话题还没有已完成的问答。";
    submit.disabled = false;
    form.onsubmit = async event => {
      event.preventDefault();
      if (dialog.getAttribute("aria-busy") === "true") return;
      formBusy(dialog, true);
      try {
        await api("/api/assistant/new-topic", {
          method: "POST", headers: { "Idempotency-Key": key },
          body: JSON.stringify({ session_id: page.session_id, through: page.through }),
        });
        if (signal.aborted) return;
        dialog.close();
        onSwitched();
      } catch (err) {
        formBusy(dialog, false);
        status.className = "result bad";
        status.textContent = err.message;
        if (err.status === 409) submit.disabled = true;
      }
    };
  } catch (err) {
    status.className = "result bad";
    status.textContent = err.message;
  }
}
