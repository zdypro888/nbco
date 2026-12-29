import { formBusy, formTool, openForm } from "./team.js";

const roleFields = new Set(["collaborator_ids", "reviewer_ids", "watcher_ids"]);

function positiveID(value, error) {
  const id = Number(value);
  if (!Number.isSafeInteger(id) || id <= 0) throw new Error(error);
  return id;
}

// Validate the entire form before creating a project. A second attempt after
// assignment fails must reuse the already-created project.
export function assignmentInput(values) {
  const text = key => String(values.get(key) || "").trim();
  const title = text("title");
  if (!title) throw new Error("请填写任务标题。");
  const args = {
    title, description: text("description") || title,
    priority: text("priority") || "normal",
  };
  let projectName = "";
  if (text("project") === "new") {
    projectName = text("projectName");
    if (!projectName) throw new Error("请填写新项目的名称。");
  } else {
    args.project_id = positiveID(text("project"), "请选择项目。");
  }
  if (text("assignee") !== "auto") args.assignee_id = positiveID(text("assignee"), "请选择负责人。");
  if (text("acceptance")) args.acceptance = text("acceptance");
  if (text("deadline")) {
    const end = new Date(text("deadline"));
    if (Number.isNaN(end.getTime())) throw new Error("请检查截止时间。");
    args.deadline = end.toISOString();
  }
  for (const [key, role] of values) {
    if (!key.startsWith("person-") || !roleFields.has(role)) continue;
    const id = positiveID(key.slice(7), "参与者无效，请重新选择。");
    if (id !== args.assignee_id) (args[role] ||= []).push(id);
  }
  return { args, projectName };
}

export async function submitAssignment(values, send, projectReady, signal, followup) {
  const { args, projectName } = assignmentInput(values);
  if (followup) {
    args.followup_id = positiveID(followup.id, "跟进事项已失效，请重新打开。");
    if (!args.assignee_id) throw new Error("请明确选择负责人。");
    if (followup.project_id && followup.project_id !== args.project_id) throw new Error("请使用群聊对应的项目。");
  }
  signal.throwIfAborted();
  if (projectName) {
    const project = await send("create_project", { name: projectName });
    signal.throwIfAborted();
    args.project_id = positiveID(project.data?.project_id, "未收到项目编号，请刷新项目列表后核对。");
    projectReady(args.project_id, projectName);
  }
  const task = await send("assign_task", args);
  return {
    id: positiveID(task.data?.task_id, "未收到任务编号，请刷新任务看板核对。"),
    created: task.data.created, result: task.result,
  };
}

function installPicker(form, options, userID, followup) {
  const { project, assignee, projectName } = form.elements;
  const projectSection = form.querySelector("[data-project-name]");
  const participants = form.querySelector("[data-participants]");
  const rows = participants.querySelector(".participant-list");
  if (followup && !followup.project_id && options.projects.length > 1) project.add(new Option("请选择项目", ""));
  for (const p of options.projects) {
    if (!followup?.project_id || followup.project_id === p.id) project.add(new Option(`${p.name} · #${p.id}`, p.id));
  }
  if (!followup?.project_id) project.add(new Option("＋ 新建项目", "new"));
  if (followup) assignee.add(new Option("请选择负责人", ""));
  else if (options.people.some(person => person.worker)) assignee.add(new Option("自动匹配 AI 员工", "auto"));
  for (const person of options.people) {
    const me = person.id === userID;
    const label = `${person.name}${me ? "（我）" : person.worker ? "（AI）" : ""} · #${person.id}`;
    assignee.add(new Option(label, person.id, me, me));
    if (person.worker || me) continue;
    const row = document.createElement("label");
    const name = document.createElement("span");
    name.textContent = label;
    const role = document.createElement("select");
    role.className = "select";
    role.name = `person-${person.id}`;
    role.add(new Option("不参与", ""));
    role.add(new Option("协作", "collaborator_ids"));
    role.add(new Option("验收", "reviewer_ids"));
    role.add(new Option("关注", "watcher_ids"));
    row.append(name, role);
    rows.append(row);
  }
  const update = () => {
    projectName.required = project.value === "new";
    projectSection.hidden = !projectName.required;
    for (const row of rows.children) {
      const role = row.querySelector("select");
      row.hidden = role.disabled = role.name === `person-${assignee.value}`;
      if (role.disabled) role.value = "";
    }
    participants.hidden = !rows.querySelector("select:enabled");
  };
  assignee.onchange = project.onchange = update;
  update();
  return (id, name) => {
    project.add(new Option(`${name} · #${id}`, id, true, true), project.options.length - 1);
    project.value = String(id);
    projectName.value = "";
    projectName.required = false;
    projectSection.hidden = true;
    form.querySelector("[role=status]").textContent = `项目「${name}」已创建，重试时可继续使用。`;
  };
}

export function composeTask({ api, invoke, signal, userID, onSuccess, followup }) {
  const dialog = openForm(followup ? "将群聊跟进转为任务" : "创建任务", "", signal);
  dialog.classList.add("task-composer");
  const host = dialog.querySelector(".dialog-body");
  const send = formTool(invoke);
  async function load() {
    host.innerHTML = '<p role="status">正在获取可选项目和负责人…</p>';
    let options;
    try {
      options = await api("/api/task-options");
    } catch (err) {
      if (!dialog.open) return;
      host.innerHTML = '<p role="alert"></p><button type="button" class="btn">重新加载</button>';
      host.querySelector("p").textContent = err.message;
      host.querySelector("button").onclick = load;
      return;
    }
    if (!dialog.open) return;
    if (followup?.project_id && !options.projects.some(p => p.id === followup.project_id)) {
      host.innerHTML = '<p role="alert">群聊对应的项目已归档或你没有派发权限。可以返回跟进清单，关联你能查看的在办任务。</p>';
      return;
    }
    host.innerHTML = `<form><fieldset>
      ${followup ? '<p class="form-hint">请核对 AI 整理的标题和说明。任务成员会看到提交的内容，系统不会附上群聊原文。</p>' : ""}
      <label class="field">任务标题<input class="input" name="title" maxlength="200" required placeholder="例如，整理本周客户反馈"></label>
      <div class="compose-pair">
        <label class="field">项目<select class="select" name="project" required></select></label>
        <label class="field">负责人<select class="select" name="assignee" required></select></label>
      </div>
      <label class="field" data-project-name>新项目名称<input class="input" name="projectName" maxlength="100" placeholder="例如，产品改进"></label>
      <label class="field">任务说明<textarea class="textarea" name="description" rows="3" maxlength="12000" placeholder="描述交付内容，留空时使用标题"></textarea></label>
      <label class="field">验收标准<input class="input" name="acceptance" maxlength="2000" placeholder="例如，按影响人数排序，附上原始反馈"></label>
      <div class="compose-pair">
        <label class="field">截止时间（本地时间）<input class="input" name="deadline" type="datetime-local"></label>
        <label class="field">优先级<select class="select" name="priority">
          <option value="normal">普通</option><option value="high">高</option><option value="low">低</option>
        </select></label>
      </div>
      <details data-participants>
        <summary>添加协作者、验收人或关注者</summary>
        <p>协作者可以提交成果。验收人可以通过或打回。关注者只能查看。</p>
        <div class="participant-list"></div>
      </details>
      <p role="status"></p>
      <div class="form-error" role="alert"></div>
      <div class="compose-submit"><small>相同项目内的重复派单会合并到已有任务。</small>
        <button class="btn primary" type="submit">创建任务</button>
      </div>
    </fieldset></form>`;
    const form = host.querySelector("form");
    const projectReady = installPicker(form, options, userID, followup);
    if (followup) {
      form.elements.title.value = followup.title;
      form.elements.description.value = followup.content;
    }
    form.elements.title.focus();
    form.onsubmit = async event => {
      event.preventDefault();
      if (form.querySelector("fieldset").disabled) return;
      const values = new FormData(form);
      const button = form.querySelector('[type="submit"]');
      const feedback = form.querySelector("[role=alert]");
      button.textContent = "正在创建…";
      feedback.textContent = "";
      formBusy(dialog, true);
      let task;
      try {
        task = await submitAssignment(values, send, projectReady, signal, followup);
      } catch (err) {
        if (!dialog.open) return;
        feedback.textContent = err.message;
        feedback.scrollIntoView({ block: "nearest" });
        return;
      } finally {
        button.textContent = "创建任务";
        formBusy(dialog, false);
      }
      if (!dialog.open) return;
      dialog.close();
      await onSuccess(task);
    };
  }
  void load();
  return dialog;
}
