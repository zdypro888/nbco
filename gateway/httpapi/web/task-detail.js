import { formTool } from "./team.js";

export function taskUpdatesHTML(task, { esc, fmtTime }) {
  const review = task.last_rejection;
  const label = task.status === "done" ? "已重新提交 · 上次退回意见" : "返工要求";
  const fold = text => {
    if (text.length <= 360) return esc(text);
    const chars = Array.from(text);
    if (chars.length <= 360) return esc(text);
    return `${esc(chars.slice(0, 240).join(""))}<details class="note-rest"><summary>查看剩余 ${chars.length - 240} 字</summary>${esc(chars.slice(240).join(""))}</details>`;
  };
  const reason = review ? `<div class="task-note rework-note"><strong>${label} · ${esc(review.author || "验收人")} · ${fmtTime(review.created_at)}</strong>${fold(review.content)}</div>` : "";
  if (!task.latest_progress || (review?.id && review.id === task.latest_progress_id)) return reason;
  return reason + `<div class="task-note"><strong>最新进度 / 结果 ${fmtTime(task.latest_progress_at)}</strong>${fold(task.latest_progress)}</div>`;
}

export function taskDraft(state, id, invoke) {
  const key = Number(id);
  if (!state.taskDrafts.has(key)) {
    state.taskDrafts.set(key, { send: formTool(invoke), values: {}, pending: false, files: null });
  }
  return state.taskDrafts.get(key);
}

export function taskRights(task, me) {
  const role = name => (task.participants || []).some(p => p.user_id === me.id && p.role === name);
  const owner = task.assigner_id === me.id;
  const doing = ["pending", "in_progress"].includes(task.status);
  const active = doing || task.status === "awaiting_input";
  const contribute = active && (task.assignee_id === me.id || role("collaborator"));
  const executable = contribute && doing && !task.remaining_dependencies;
  return {
    contribute,
    start: executable && task.status === "pending",
    deliver: executable,
    needsReview: task.assigner_id !== task.assignee_id || !!task.participants?.some(p => p.role === "reviewer"),
    supplement: owner && task.status === "awaiting_input",
    review: task.status === "done" && (me.is_superadmin || owner || role("reviewer")),
    manage: (active || task.status === "done") && (me.is_superadmin || owner),
  };
}

export function actionInput(action, id, revision, fields, fileCount) {
  const taskID = Number(id);
  const args = { task_id: taskID, expected_revision: Number(revision) };
  if (!Number.isSafeInteger(taskID) || taskID < 1 || !Number.isSafeInteger(args.expected_revision) || args.expected_revision < 1) {
    throw new Error("缺少任务版本，请刷新任务后再操作。");
  }
  const note = (fields.note || "").trim();
  const reason = (fields.reason || "").trim();
  switch (action) {
  case "start-task":
    return ["update_my_task_status", { ...args, status: "in_progress" }];
  case "save-progress":
    if (!note) throw new Error("请填写进度内容。");
    return ["add_progress", { ...args, content: note }];
  case "submit-task":
  case "finish-task":
    if (action === "submit-task" && !note && !fileCount) throw new Error("请填写交付说明或选择交付文件，方便验收人核对。");
    return ["update_my_task_status", { ...args, status: "done", note }];
  case "supplement-task": {
    const supplement = (fields.supplement || "").trim();
    if (!supplement) throw new Error("请先填写补充信息。");
    return ["update_assigned_task", { ...args, supplement }];
  }
  case "accept-task":
    return ["accept_task", { ...args, comment: reason }];
  case "reject-task":
    if (!reason) throw new Error("打回必须填写原因。");
    return ["reject_task", { ...args, reason }];
  case "cancel-task": {
    args.reason = (fields.cancelReason || "").trim();
    if (!args.reason) throw new Error("取消或合并任务必须填写原因。");
    const replacement = (fields.replacement || "").trim();
    if (replacement) {
      if (!/^[1-9][0-9]*$/.test(replacement) || !Number.isSafeInteger(Number(replacement)) || Number(replacement) === taskID) {
        throw new Error("请填写其他任务的有效编号，或留空以取消当前任务。");
      }
      args.superseded_by = Number(replacement);
    }
    return ["cancel_assigned_task", args];
  }
  default:
    throw new Error("不支持的任务操作。");
  }
}

export function fileSummary(batch, esc, fmtBytes, action = "clear-delivery") {
  if (!batch?.items.length) return "";
  return `<ul>${batch.items.map(({ file, id }) => `<li>${esc(file.name)} · ${fmtBytes(file.size)}${id ? " · 已上传" : ""}</li>`).join("")}</ul>
    <button type="button" class="btn subtle" data-action="${action}">移除所选文件</button>`;
}

export function taskActionsHTML(task, me, draft, { esc, icon, fmtBytes }) {
  const rights = taskRights(task, me);
  if (!rights.contribute && !rights.review && !rights.manage) return "";
  const data = `data-id="${task.id}" data-revision="${task.revision}"`;
  const input = (field, label, hint) => `<label class="field">${label}
    <textarea class="textarea" data-task-field="${field}" rows="3" maxlength="12000" placeholder="${hint}">${esc(draft.values[field] || "")}</textarea></label>`;
  const button = (action, label, style = "", glyph = "") => `<button type="button" class="btn ${style}" data-action="${action}" ${data}>${glyph ? icon(glyph) : ""}${label}</button>`;
  const cancelDraft = draft.values.cancelReason || draft.values.replacement;
  const stale = draft.revision && draft.revision !== task.revision;
  return `<fieldset class="form task-actions" ${data} ${draft.pending ? "disabled" : ""}>
    ${stale ? '<p class="draft-hint">任务已更新，以下是之前的草稿，请核对后再提交。</p>' : ""}
    ${rights.contribute ? `
      ${rights.start ? button("start-task", "开始处理", "", "player-play") : ""}
      ${input("note", rights.deliver ? "进度或交付说明" : "进度记录", rights.deliver ? "写下已完成的工作、结果或交付链接" : "记录当前情况或需要的帮助")}
      ${rights.deliver ? `<label class="file-picker btn">${icon("upload")}选择交付文件
        <input type="file" multiple aria-label="选择交付文件" id="taskFiles"></label>
        <small>仅在提交成果时上传，最多 10 个文件。</small>
        <div id="delivery-summary">${fileSummary(draft.files, esc, fmtBytes)}</div>` :
        `<small>${task.remaining_dependencies ? "前置任务验收后即可开工或提交。" : "请等待发起人补充资料。"}</small>`}
      <div class="toolbar">
        ${button("save-progress", "记录进度")}
        ${rights.deliver ? (rights.needsReview ? button("submit-task", "提交验收", "primary", "send") :
          button("finish-task", "完成并归档", "primary", "check")) : ""}
      </div>` : ""}
    ${rights.supplement ? `${input("supplement", "补充信息", "补充执行所需的内容，将追加到任务说明")}
      ${button("supplement-task", "补充信息并继续", "primary")}` : ""}
    ${rights.review ? `${input("reason", "验收评语或原因", "打回时请写明要修改的内容")}
      <div class="toolbar">
        ${button("accept-task", "验收通过", "primary", "check")}
        ${button("reject-task", "打回", "", "arrow-back-up")}
      </div>` : ""}
    ${rights.manage ? `<details class="task-cancel"${cancelDraft ? " open" : ""}>
      <summary>取消或合并任务</summary>
      ${input("cancelReason", "取消或合并原因", "说明为什么要取消或合并此任务")}
      <label class="field">替代任务编号（仅合并时填写）
        <input class="input" data-task-field="replacement" inputmode="numeric" value="${esc(draft.values.replacement || "")}" placeholder="例如 42"></label>
      ${button("cancel-task", "确认取消或合并", "danger", "x")}
    </details>` : ""}
    <div id="task-feedback" role="alert" hidden></div>
  </fieldset>`;
}

function more(kind, before) {
  if (!before) return "";
  return `<button type="button" class="btn subtle" data-action="more-activity" data-page="${kind}" data-before="${before}">查看更早的${kind === "before" ? "进度" : "文件"}</button>`;
}

export function activityHTML(data, stream, { esc, fmtTime, fmtBytes, icon }) {
  const output = [];
  if (!stream || stream === "file_before") {
    const files = (data.files || []).map(file => `<button type="button" class="activity-file" data-action="download-file"
      data-id="${file.id}" data-filename="${esc(file.name)}">
      <span>${esc(file.name || `文件 #${file.id}`)}<small>${file.output ? "交付" : "输入"} · ${fmtBytes(file.size_bytes)}${file.caption && file.caption !== "交付文件" ? " · " + esc(file.caption) : ""}</small></span>
      ${icon("download")}</button>`).join("");
    if (files) output.push(`${stream ? "" : "<strong>任务文件</strong>"}${files}${more("file_before", data.next_file_before)}`);
  }
  if (data.checklist?.length) {
    output.push(`<strong>工作清单</strong><ul class="activity-checklist">${data.checklist.map(i =>
      `<li>${i.done ? "已完成" : "待完成"} · ${esc(i.item)}</li>`).join("")}</ul>`);
  }
  if (!stream || stream === "before") {
    const notes = (data.progress || []).map(p => `<div class="activity-note">
      <small>${esc(p.author || "系统")} · ${fmtTime(p.created_at)}</small><div>${esc(p.content)}</div></div>`).join("");
    if (notes) output.push(`${stream ? "" : "<strong>进度记录</strong>"}${notes}${more("before", data.next_before)}`);
  }
  return output.join("") || '<p>还没有进度或文件。</p>';
}

export async function loadActivity(details, api, ui, button) {
  if (!details?.isConnected || details.dataset.busy || (!button && details.dataset.loaded)) return;
  const target = details.querySelector(".activity-feed");
  const stream = button?.dataset.page || "";
  const search = stream ? `?${stream}=${button.dataset.before}` : "";
  details.dataset.busy = "true";
  target.setAttribute("aria-busy", "true");
  if (button) button.disabled = true;
  else target.textContent = "正在读取…";
  const error = details.querySelector("[role=alert]");
  error.textContent = "";
  try {
    const data = await api(`/api/tasks/${details.dataset.task}/activity${search}`);
    if (!details.isConnected) return;
    if (data.revision !== Number(details.dataset.revision)) {
      target.innerHTML = '<button class="btn" data-action="refresh-task">任务已更新，刷新详情</button>';
      return;
    }
    const html = activityHTML(data, stream, ui);
    if (stream) {
      button.insertAdjacentHTML("beforebegin", html);
      button.remove();
    } else target.innerHTML = html;
    details.dataset.loaded = "true";
  } catch (err) {
    if (!details.isConnected) return;
    if (!stream) target.innerHTML = '<button class="btn" data-action="more-activity">重试</button>';
    error.textContent = err.message;
  } finally {
    delete details.dataset.busy;
    target.setAttribute("aria-busy", "false");
    if (button) button.disabled = false;
  }
}
