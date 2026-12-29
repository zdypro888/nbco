package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

type milestonePlanInput struct {
	MilestoneID int64 `json:"milestone_id"`
	ProjectID   int64 `json:"project_id"`
	Tasks       []struct {
		AssigneeID     int64   `json:"assignee_id"`
		Kind           string  `json:"kind"`
		Title          string  `json:"title"`
		Goal           string  `json:"goal"`
		Description    string  `json:"description"`
		Acceptance     string  `json:"acceptance"`
		Deadline       string  `json:"deadline"`
		Priority       string  `json:"priority"`
		DependsOn      []int64 `json:"depends_on"`
		DependsOnSteps []int   `json:"depends_on_steps"`
	} `json:"tasks"`
}

func milestonePlanTool(d Deps, u *store.User, preview bool) ai.Tool {
	name, desc := "decompose_milestone", "把里程碑一次拆成多个任务并派发，整批提交。只想了解分工时先用 preview_milestone。"
	if preview {
		name, desc = "preview_milestone", "预览里程碑任务的分工、依据和前置关系，不创建任务或通知。确认后可将明确的 assignee_id 与 kind 交给 decompose_milestone。"
	}
	desc += " 省略 assignee_id 可自动派单。depends_on 填同项目已有任务 ID，depends_on_steps 填本批前序步骤号（从 1 开始）。"
	schema := obj(map[string]any{
		"milestone_id": p("integer", "里程碑ID"),
		"project_id":   p("integer", "任务归属的项目ID"),
		"tasks": map[string]any{
			"type": "array", "description": "任务列表",
			"items": obj(map[string]any{
				"assignee_id":      p("integer", "执行人用户ID（省略=自动选 AI 员工）"),
				"kind":             taskKindParam("任务类型（可选；用于能力匹配和同类结果学习）"),
				"title":            p("string", "任务标题"),
				"goal":             p("string", "为什么做（可选）"),
				"description":      p("string", "做什么"),
				"acceptance":       p("string", "验收标准（可选）"),
				"deadline":         p("string", "截止时间 ISO8601（可选）"),
				"priority":         enumP("优先级，可选", "low", "normal", "high"),
				"depends_on_steps": arr("integer", "依赖本批前面第几项，从 1 开始。填步骤号，不填任务 ID。"),
				"depends_on":       arr("integer", "前置任务ID列表（同项目，可选）"),
			}, "title", "description"),
		},
	}, "milestone_id", "project_id", "tasks")
	return tool(name, desc, schema, func(ctx context.Context, raw json.RawMessage) (string, error) {
		var in milestonePlanInput
		if err := decode(raw, &in); err != nil {
			return invalidToolArgumentsResult(err), nil
		}
		return planMilestone(ctx, d, u, in, preview)
	})
}

// Validate the whole request before matching. Explicit assignments reserve
// capacity even when they appear after the jobs to be assigned automatically.
func planMilestone(ctx context.Context, d Deps, u *store.User, in milestonePlanInput, preview bool) (string, error) {
	if len(in.Tasks) == 0 {
		return rejectedToolResult("invalid_arguments", "至少要有一个任务。"), nil
	}
	m, g, err := loadMilestoneWithGoal(ctx, d.Store, in.MilestoneID)
	if errors.Is(err, store.ErrNotFound) {
		return rejectedToolResult("not_found", "里程碑或目标不存在。"), nil
	}
	if err != nil {
		return "", err
	}
	if !u.IsSuperadmin && g.OwnerID != u.ID {
		return rejectedToolResult("forbidden", "只有目标 owner 或超管能拆解里程碑。"), nil
	}
	if m.Status != store.GoalActive || g.Status != store.GoalActive {
		return rejectedToolResult("inactive", "目标和里程碑必须都在推进中。"), nil
	}
	pj, err := d.Store.ProjectByID(ctx, in.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return rejectedToolResult("not_found", "项目不存在。"), nil
	}
	if err != nil {
		return "", err
	}
	if !u.IsSuperadmin && pj.CreatorID != u.ID {
		return rejectedToolResult("forbidden", "只能往自己创建的项目里派任务。"), nil
	}
	if pj.Status != store.ProjectActive {
		return rejectedToolResult("inactive", "项目已归档，不能再派任务。"), nil
	}
	steps := make([]store.MilestoneStep, len(in.Tasks))
	var explicit []int64
	notes := make([]string, len(steps))
	var jobs []dispatchJob
	var deps []int64
	for i, st := range in.Tasks {
		if strings.TrimSpace(st.Title) == "" {
			return rejectedToolResult("invalid_arguments", "每个任务都要有标题。"), nil
		}
		if st.AssigneeID < 0 {
			return rejectedToolResult("invalid_assignee", fmt.Sprintf("第 %d 项执行人编号无效。", i+1)), nil
		}
		if strings.TrimSpace(st.Kind) != "" && !store.IsTaskKind(st.Kind) {
			return rejectedToolResult("invalid_arguments", fmt.Sprintf("第 %d 项任务类型无效。", i+1)), nil
		}
		switch st.Priority {
		case "", "low", "normal", "high":
		default:
			return rejectedToolResult("invalid_arguments", fmt.Sprintf("第 %d 项优先级须为 low、normal 或 high。", i+1)), nil
		}
		st.DependsOnSteps = uniquePlanRefs(st.DependsOnSteps)
		st.DependsOn = uniquePlanRefs(st.DependsOn)
		for _, n := range st.DependsOnSteps {
			if n < 1 || n > i {
				return rejectedToolResult("invalid_dependency", fmt.Sprintf("第 %d 项只能依赖本批已列出的前序步骤，编号从 1 开始。", i+1)), nil
			}
		}
		deps = append(deps, st.DependsOn...)
		deadline, err := parseDeadline(st.Deadline, d.TZ)
		if err != nil {
			return invalidToolArgumentsResult(err), nil
		}
		steps[i] = store.MilestoneStep{Task: &store.Task{
			ProjectID: pj.ID, AssignerID: u.ID, AssigneeID: st.AssigneeID,
			Title: strings.TrimSpace(st.Title), Goal: st.Goal, Description: st.Description,
			Acceptance: st.Acceptance, Kind: nonEmptyTaskKind(st.Kind, store.TaskKindGeneral),
			Priority: st.Priority, Deadline: deadline, DependsOn: st.DependsOn, MilestoneID: &m.ID,
		}, DependsOnSteps: st.DependsOnSteps}
		if st.AssigneeID == 0 {
			jobs = append(jobs, dispatchJob{Kind: st.Kind, Text: strings.Join([]string{st.Title, st.Description, st.Acceptance}, "\n")})
		} else {
			explicit = append(explicit, st.AssigneeID)
		}
	}
	if err := d.Store.CheckTaskDependencies(ctx, pj.ID, deps); err != nil {
		return milestonePlanError(err)
	}
	explicit = uniquePlanRefs(explicit)
	assignees, err := d.Store.ActiveAssignees(ctx, explicit)
	if err != nil {
		return "", err
	}
	if len(assignees) != len(explicit) {
		return rejectedToolResult("invalid_assignee", "指定的执行人不存在或已停用。"), nil
	}
	if err := checkDispatchGrants(ctx, d, u, assignees); err != nil {
		return milestonePlanError(err)
	}
	if len(jobs) > 0 {
		pool, err := newDispatchPool(ctx, d, u, 0)
		if err != nil {
			return dispatchError(err)
		}
		for _, step := range steps {
			if id := step.Task.AssigneeID; id != 0 {
				pool.reserved[id]++
			}
		}
		plans := planDispatchBatch(ctx, d, u, jobs, pool.workers, pool.caps)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		for i, step := range steps {
			if step.Task.AssigneeID != 0 {
				continue
			}
			best := pool.pick(d, plans[0])
			plans = plans[1:]
			step.Task.AssigneeID = best.w.ID
			step.Task.Kind = best.kind
			assignees[best.w.ID] = best.w
			notes[i] = best.note()
		}
		// The model call can outlive a grant. Writes check again in the
		// transaction. A preview has no transaction of its own.
		if preview {
			if err := checkDispatchGrants(ctx, d, u, assignees); err != nil {
				return milestonePlanError(err)
			}
		}
	}
	var b strings.Builder
	if preview {
		fmt.Fprintf(&b, "「%s」分工预览，尚未创建任务或通知执行人。按此方案执行时请明确传入 assignee_id 和 kind。\n", m.Title)
		for i, step := range steps {
			t := step.Task
			fmt.Fprintf(&b, "%d. %s → %s (assignee_id=%d, kind=%s)%s", i+1, t.Title, assignees[t.AssigneeID].Name, t.AssigneeID, t.Kind, notes[i])
			if len(t.DependsOn) > 0 {
				fmt.Fprintf(&b, "，依赖已有任务 %v", t.DependsOn)
			}
			if len(step.DependsOnSteps) > 0 {
				fmt.Fprintf(&b, "，依赖步骤 %v", step.DependsOnSteps)
			}
			b.WriteByte('\n')
		}
		return b.String(), nil
	}
	created, err := d.Store.CreateMilestonePlan(ctx, steps)
	if err != nil {
		return milestonePlanError(err)
	}
	fmt.Fprintf(&b, "已为里程碑「%s」（%s）创建 %d 个任务：\n", m.Title, internalRef("里程碑", m.ID), len(created))
	for _, t := range created {
		if t.AssigneeID != u.ID {
			notifyTaskUser(ctx, d, t.ID, assignees[t.AssigneeID], fmt.Sprintf("📌 %s 给你分配了任务「%s」（%s）\n%s", u.Name, t.Title, internalRef("任务", t.ID), t.Description))
		}
		fmt.Fprintf(&b, "- %s：%s → %s\n", internalRef("任务", t.ID), t.Title, assignees[t.AssigneeID].Name)
	}
	for _, assignee := range assignees {
		wakeWorker(d, assignee)
	}
	return b.String(), nil
}

// Preserve the order displayed in the preview and stored on the created task.
func uniquePlanRefs[T int | int64](refs []T) []T {
	if len(refs) < 2 {
		return refs
	}
	seen := make(map[T]bool, len(refs))
	out := make([]T, 0, len(refs))
	for _, ref := range refs {
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

func checkDispatchGrants(ctx context.Context, d Deps, u *store.User, assignees map[int64]*store.User) error {
	if u.IsSuperadmin || len(assignees) == 0 {
		return nil
	}
	grants, err := d.Store.PermsOf(ctx, u.ID)
	if err != nil {
		return err
	}
	for id := range assignees {
		if id != u.ID && !perm.CheckActive(grants, perm.ActCreateProject, id) {
			return store.ErrForbidden
		}
	}
	return nil
}

func milestonePlanError(err error) (string, error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		return rejectedToolResult("inactive", "目标、项目或执行人状态已改变，请刷新后再派单。"), nil
	case errors.Is(err, store.ErrNotFound):
		return rejectedToolResult("invalid_dependency", "depends_on 必须是同项目已有任务 ID。"), nil
	case errors.Is(err, store.ErrForbidden):
		return rejectedToolResult("forbidden", "需要对所有执行人的 create_project 权限。"), nil
	default:
		return "", err
	}
}
