package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

type planningFixture struct {
	s          *store.Store
	boss, a, b *store.User
	input      map[string]any
	mid        int64
}

func newPlanningFixture(t *testing.T, admin bool) planningFixture {
	t.Helper()
	s, ctx := openToolsTestStore(t), t.Context()
	boss := mkToolsUser(t, s, "boss", admin)
	project := mkToolsProject(t, s, boss.ID)
	g, err := s.CreateGoal(ctx, "release", "", boss.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.CreateMilestone(ctx, g.ID, "launch", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string) *store.User {
		w, _, err := s.CreateWorker(ctx, name, boss.ID)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	return planningFixture{s, boss, add("A"), add("B"), map[string]any{"project_id": project.ID, "milestone_id": m.ID}, m.ID}
}

func TestMilestonePreviewAndBalancedDispatch(t *testing.T) {
	f := newPlanningFixture(t, true)
	calls := 0
	d := Deps{Store: f.s, TZ: time.UTC, SubcallAI: func(_ context.Context, _ *store.User, req SubcallRequest) (string, error) {
		calls++
		if !strings.Contains(req.Prompt, "T4") {
			t.Fatalf("not a single batch: %s", req.Prompt)
		}
		return `{"plans":[{"index":3,"task_kind":"research"},{"index":1,"task_kind":"materials"},{"index":4,"task_kind":"review"},{"index":2,"task_kind":"operations"}]}`, nil
	}}
	ts := ForUser(d, f.boss, nil)
	steps := []map[string]any{
		{"title": "T1", "description": "1", "kind": "engineering"},
		{"title": "T2", "description": "2"},
		{"title": "T3", "description": "3", "depends_on_steps": []int{1}},
		{"title": "T4", "description": "4", "depends_on_steps": []int{1, 2, 2}},
	}
	f.input["tasks"] = steps
	preview := callToolByName(t, ts, "preview_milestone", f.input)
	for _, part := range []string{"尚未创建", "T1 → A", "T2 → B", "T3 → A", "T4 → B", "kind=engineering", "kind=operations", "依赖步骤 [1 2]"} {
		if !strings.Contains(preview, part) {
			t.Fatalf("missing %s: %s", part, preview)
		}
	}
	if calls != 1 {
		t.Fatalf("semantic calls=%d", calls)
	}
	if tasks, err := f.s.TasksOfMilestone(t.Context(), f.mid); err != nil || len(tasks) != 0 {
		t.Fatalf("preview mutated tasks: %+v %v", tasks, err)
	}
	if r, err := f.s.ClaimNextWorkerRun(t.Context(), f.a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("preview created a run: %+v %v", r, err)
	}
	out := callToolByName(t, ts, "decompose_milestone", f.input)
	tasks, err := f.s.TasksOfMilestone(t.Context(), f.mid)
	if err != nil || len(tasks) != 4 || calls != 2 {
		t.Fatalf("result=%s tasks=%+v calls=%d err=%v", out, tasks, calls, err)
	}
	for i, want := range []int64{f.a.ID, f.b.ID, f.a.ID, f.b.ID} {
		if tasks[i].AssigneeID != want {
			t.Fatalf("item %d: %v", i, tasks[i])
		}
	}
	if deps := tasks[3].DependsOn; len(deps) != 2 || deps[0] != tasks[0].ID || deps[1] != tasks[1].ID {
		t.Fatalf("resolved deps=%v", deps)
	}
	if tasks[0].Kind != "engineering" || tasks[2].Kind != "research" {
		t.Fatal("wrong task kinds")
	}
	t.Log(out)
}

func TestMilestoneExplicitReservationAndDependencyGate(t *testing.T) {
	f := newPlanningFixture(t, true)
	ctx := t.Context()
	d := Deps{Store: f.s, TZ: time.UTC}
	ts := ForUser(d, f.boss, nil)
	f.input["tasks"] = []map[string]any{
		{"title": "prepare", "description": "draft"},
		{"title": "review", "description": "check", "assignee_id": f.a.ID, "depends_on_steps": []int{1}},
	}
	out := callToolByName(t, ts, "decompose_milestone", f.input)
	if !strings.Contains(out, "prepare → B") {
		t.Fatalf("later fixed assignment ignored: %s", out)
	}
	if run, err := f.s.ClaimNextWorkerRun(ctx, f.a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dependent run claimed: %+v err=%v", run, err)
	}
	tasks, err := f.s.TasksOfMilestone(ctx, f.mid)
	if err != nil || len(tasks) != 2 {
		t.Fatal(tasks, err)
	}
	submitted, _, err := f.s.SubmitTask(ctx, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := f.s.ClaimNextWorkerRun(ctx, f.a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unreviewed task unblocked successor: %+v err=%v", r, err)
	}
	if _, _, err := f.s.ReviewTask(ctx, submitted.ID, submitted.Revision, f.boss.ID, store.TaskOutcomeAccepted, "pass"); err != nil {
		t.Fatal(err)
	}
	if r, err := f.s.ClaimNextWorkerRun(ctx, f.a.ID); err != nil || r.TaskID == nil || *r.TaskID != tasks[1].ID {
		t.Fatalf("ready task not claimed: %+v err=%v", r, err)
	}
}

func TestMilestoneValidationPrecedesMatching(t *testing.T) {
	f := newPlanningFixture(t, true)
	d := Deps{Store: f.s, TZ: time.UTC, SubcallAI: func(context.Context, *store.User, SubcallRequest) (string, error) {
		t.Fatal("invalid plan reached model")
		return "", nil
	}}
	ts := ForUser(d, f.boss, nil)
	for _, bad := range []map[string]any{
		{"depends_on_steps": []int{0}}, {"depends_on_steps": []int{2}}, {"depends_on_steps": []int{3}}, {"depends_on": []int{987654}}, {"deadline": "not-a-date"},
		{"priority": "fast"}, {"kind": "foo"}, {"assignee_id": -1}, {"assignee_id": 987654},
	} {
		bad["title"], bad["description"] = "check", "result"
		f.input["tasks"] = []map[string]any{{"title": "prepare", "description": "draft"}, bad}
		for _, name := range []string{"preview_milestone", "decompose_milestone"} {
			if out := callToolByName(t, ts, name, f.input); !ToolResultRejected(out) {
				t.Fatalf("accepted %s: %s", name, out)
			}
		}
	}
	if tasks, err := f.s.TasksOfMilestone(t.Context(), f.mid); err != nil || len(tasks) != 0 {
		t.Fatalf("partial commit: %v %v", tasks, err)
	}
}

func TestDispatchEligibleWorkersAndReassignment(t *testing.T) {
	f := newPlanningFixture(t, false)
	ctx := t.Context()
	admin := mkToolsUser(t, f.s, "admin", true)
	if err := f.s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: f.boss.ID, Action: perm.ActCreateProject, Target: fmt.Sprint(f.b.ID), GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	d := Deps{Store: f.s, TZ: time.UTC, SubcallAI: func(_ context.Context, _ *store.User, req SubcallRequest) (string, error) {
		if strings.Contains(req.Prompt, fmt.Sprintf(`"worker_id":%d`, f.a.ID)) {
			t.Fatalf("out-of-scope candidate in prompt")
		}
		return fmt.Sprintf(`{"scores":[{"worker_id":%d,"score":5}]}`, f.a.ID), nil
	}}
	id, _, _, err := pickWorkerAssignee(ctx, d, f.boss, 0, "", "note")
	if err != nil || id != f.b.ID {
		t.Fatalf("worker=%d err=%v", id, err)
	}
	if _, _, _, err := pickWorkerAssignee(ctx, d, f.boss, f.b.ID, "", "note"); !errors.Is(err, errNoCandidate) {
		t.Fatalf("expected no alternative: %v", err)
	}
	f.input["tasks"] = []map[string]any{{"title": "draft", "description": "draft", "assignee_id": f.a.ID}}
	if out := callToolByName(t, ForUser(d, f.boss, nil), "preview_milestone", f.input); !ToolResultRejected(out) {
		t.Fatalf("unexpected preview: %s", out)
	}
}

func TestDispatchPoolUsesSameKindHistory(t *testing.T) {
	f := newPlanningFixture(t, true)
	ctx := t.Context()
	pid := f.input["project_id"].(int64)
	task, err := f.s.CreateTask(ctx, &store.Task{ProjectID: pid, AssignerID: f.boss.ID, AssigneeID: f.a.ID, Title: "context", Kind: "engineering"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordTaskOutcome(ctx, store.TaskOutcomeInput{TaskID: task.ID, AssigneeID: f.a.ID, ReviewerID: f.boss.ID, TaskKind: task.Kind, Outcome: store.TaskOutcomeAccepted}); err != nil {
		t.Fatal(err)
	}
	pool, err := newDispatchPool(ctx, Deps{Store: f.s}, f.boss, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st := pool.stats[f.a.ID]; st.Open != 1 || st.Outcomes["engineering"].Accepted != 1 || st.Outcomes["review"].Accepted != 0 {
		t.Fatalf("stats=%+v", st)
	}
	if best := pool.pick(Deps{}, workerDispatchPlan{Kind: "engineering"}); best.w.ID != f.a.ID {
		t.Fatal("same-kind history was ignored")
	}
	if best := pool.pick(Deps{}, workerDispatchPlan{Kind: "research"}); best.w.ID != f.b.ID {
		t.Fatal("history leaked to a different kind")
	}
}

func TestMilestoneRechecksGrantAfterMatching(t *testing.T) {
	f := newPlanningFixture(t, false)
	admin := mkToolsUser(t, f.s, "admin", true)
	ctx := t.Context()
	target := fmt.Sprint(f.a.ID)
	f.input["tasks"] = []map[string]any{{"title": "draft", "description": "write"}}
	for _, name := range []string{"preview_milestone", "decompose_milestone"} {
		if err := f.s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: f.boss.ID, Action: perm.ActCreateProject, Target: target, GrantedBy: admin.ID}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		d := Deps{Store: f.s, TZ: time.UTC, SubcallAI: func(context.Context, *store.User, SubcallRequest) (string, error) {
			calls++
			if err := f.s.RevokePerm(ctx, admin.ID, store.KindActive, f.boss.ID, perm.ActCreateProject, target); err != nil {
				t.Fatal(err)
			}
			return "{}", nil
		}}
		out := callToolByName(t, ForUser(d, f.boss, nil), name, f.input)
		if calls != 1 || !ToolResultRejected(out) || !strings.Contains(out, "forbidden") {
			t.Fatalf("%s, calls=%d: %s", name, calls, out)
		}
	}
	if tasks, err := f.s.TasksOfMilestone(ctx, f.mid); err != nil || len(tasks) > 0 {
		t.Fatalf("unexpected write: %+v, %v", tasks, err)
	}
}

func TestMilestoneCommitUsesCurrentGrants(t *testing.T) {
	f := newPlanningFixture(t, false)
	admin := mkToolsUser(t, f.s, "admin", true)
	ctx := t.Context()
	makeStep := func(id int64) store.MilestoneStep {
		return store.MilestoneStep{Task: &store.Task{Title: "plan", ProjectID: f.input["project_id"].(int64), MilestoneID: &f.mid, AssignerID: f.boss.ID, AssigneeID: id}}
	}
	for _, target := range []string{fmt.Sprint(f.a.ID), store.TargetAll} {
		if err := f.s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: f.boss.ID, Action: perm.ActCreateProject, Target: target, GrantedBy: admin.ID}); err != nil {
			t.Fatal(err)
		}
		if target != store.TargetAll {
			if _, err := f.s.CreateMilestonePlan(ctx, []store.MilestoneStep{makeStep(f.a.ID), makeStep(f.b.ID)}); !errors.Is(err, store.ErrForbidden) {
				t.Fatal("missing grant on second step", err)
			}
		}
		id := f.a.ID
		if target == store.TargetAll {
			id = f.b.ID
		}
		if got, err := f.s.CreateMilestonePlan(ctx, []store.MilestoneStep{makeStep(f.boss.ID), makeStep(id)}); err != nil || len(got) != 2 {
			t.Fatal("valid grant", target, got, err)
		}
	}
	if tasks, err := f.s.TasksOfMilestone(ctx, f.mid); err != nil || len(tasks) != 4 {
		t.Fatal("invalid batch left a partial write", tasks, err)
	}
}
