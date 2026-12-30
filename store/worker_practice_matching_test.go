package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/workerproto"
)

func (f *practiceFixture) semantic(id, rev int64, mode string) {
	f.t.Helper()
	err := f.s.DecideWorkerPractice(f.t.Context(), id, f.boss.ID, PracticeDecision{
		Action: "publish", Revision: rev, Mode: mode, SemanticMatch: true,
		Content: NewSkillContent("对账", "核对账表", "核实币种后再加总", "仅限财务"),
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestSemanticPracticeSelectionRetryAndRestore(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.semantic(id, 1, PracticeActive)
	f.publish(id, 2, PracticeActive, "不同的旧内容")
	if err := f.s.DecideWorkerPractice(ctx, id, f.boss.ID, PracticeDecision{Action: "restore", Mode: PracticeActive, Revision: 3, Restore: 1}); err != nil {
		t.Fatal(err)
	}
	p, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || !p.Current.SemanticMatch || p.Current.Version != 3 || p.History[0].SemanticMatch || !p.History[1].SemanticMatch {
		t.Fatalf("version policy: %+v %v", p, err)
	}
	task, run := f.start("Find differences between the ledger and bank statement")
	calls := 0
	choose := func(_ context.Context, in PracticeMatchInput) (int, error) {
		calls++
		raw, _ := json.Marshal(in)
		if len(in.Options) != 1 || in.Options[0].Index != 1 || in.Options[0].Summary != "核对账表" ||
			in.Options[0].Constraints != "仅限财务" || !strings.Contains(in.Title, "ledger") || strings.Contains(string(raw), "币种") {
			t.Fatalf("unbounded choice: %s", raw)
		}
		return 1, nil
	}
	for i := range 3 {
		item, err := f.s.AssignWorkerPracticeWithMatcher(ctx, run, task, workerproto.EngineBuiltin, choose)
		if err != nil || item == nil || item.ID != id || item.Version != 3 || !strings.Contains(item.Text, "核实币种") || calls != 1 {
			t.Fatalf("iteration %d: %+v %d %v", i, item, calls, err)
		}
		if i == 1 {
			if err = f.s.ReleaseWorkerRunClaim(ctx, run.ID, run.WorkerID, run.ClaimID); err != nil {
				t.Fatal(err)
			}
			run = f.claim()
		}
	}
	f.count("worker_practice_trials", 1)
	used := true
	f.review(f.deliver(run, "", &used), TaskOutcomeRejected, "缺本月记录")
	retry := f.claim()
	if item, err := f.s.AssignWorkerPracticeWithMatcher(ctx, retry, task, workerproto.EngineBuiltin, choose); err != nil || item != nil || calls != 1 {
		t.Fatalf("rework should not re-enter selection: %v %v", item, err)
	}
	f.review(f.deliver(retry, "", nil), TaskOutcomeAccepted, "")
	drafts, err := f.s.ListWorkerPractices(ctx, PracticePending, 10, 0)
	if err != nil || len(drafts) != 1 {
		t.Fatalf("drafts: %+v %v", drafts, err)
	}
	full, err := f.s.WorkerPracticeByID(ctx, drafts[0].ID)
	if err != nil || full.Base == nil || !full.Base.SemanticMatch {
		t.Fatalf("improvement base: %+v %v", full, err)
	}
}

func TestSemanticPracticeAbstainsAndRechecksScope(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.semantic(id, 1, PracticeActive)
	never := func(context.Context, PracticeMatchInput) (int, error) {
		t.Fatal("ineligible input reached model")
		return 0, nil
	}
	scoped := func(task *Task, r *WorkerRun) {
		t.Helper()
		if got, err := f.s.AssignWorkerPracticeWithMatcher(ctx, r, task, workerproto.EngineBuiltin, never); err != nil || got != nil {
			t.Fatalf("unexpected method: %v %v", got, err)
		}
		f.review(f.deliver(r, "", nil), TaskOutcomeAccepted, "")
	}
	scoped(mkTask(t, f.s, mkProject(t, f.s, f.boss.ID).ID, f.boss.ID, f.worker.ID, "对账", nil), f.claim())
	other, err := f.s.CreateTask(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID, Title: "对账", Kind: TaskKindOperations})
	if err != nil {
		t.Fatal(err)
	}
	scoped(other, f.claim())
	other, err = f.s.CreateTaskWithWorkerRun(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID, Title: "对账"}, WorkerRunSpec{Executor: workerproto.ExecutorAgent, ScopeType: "repo", ScopeKey: "repo:elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	scoped(other, f.claim())
	task, run := f.start("这次不做对账，只检查字体")
	if got, err := f.s.AssignWorkerPractice(ctx, run, task, workerproto.EngineBuiltin); err != nil || got != nil {
		t.Fatal("semantic release must not use phrase fallback")
	}
	stale := *run
	stale.ClaimID = "stale"
	if got, err := f.s.AssignWorkerPracticeWithMatcher(ctx, &stale, task, workerproto.EngineBuiltin, never); err != nil || got != nil {
		t.Fatal("stale claim reached matcher")
	}
	for _, idx := range []int{-1, 2, 0} {
		got, err := f.s.AssignWorkerPracticeWithMatcher(ctx, run, task, workerproto.EngineBuiltin, func(context.Context, PracticeMatchInput) (int, error) { return idx, nil })
		if got != nil || (idx == 0 && err != nil) || (idx != 0 && !errors.Is(err, ErrInvalidPractice)) {
			t.Fatalf("index=%d got=%v err=%v", idx, got, err)
		}
	}
	for _, change := range []string{"replace", "release", "pause"} {
		called := false
		got, err := f.s.AssignWorkerPracticeWithMatcher(ctx, run, task, workerproto.EngineBuiltin, func(context.Context, PracticeMatchInput) (int, error) {
			called = true
			switch change {
			case "replace":
				f.semantic(id, 2, PracticeActive)
			case "release":
				if err := f.s.ReleaseWorkerRunClaim(ctx, run.ID, run.WorkerID, run.ClaimID); err != nil {
					t.Fatal(err)
				}
			case "pause":
				if err := f.s.DecideWorkerPractice(ctx, id, f.boss.ID, PracticeDecision{Action: "pause", Revision: 3}); err != nil {
					t.Fatal(err)
				}
			}
			return 1, nil
		})
		if !called || err != nil || got != nil {
			t.Fatalf("concurrent %s: invoked=%t got=%v err=%v", change, called, got, err)
		}
		if change == "release" {
			run = f.claim()
		}
	}
	f.count("worker_practice_trials", 0)
}

func TestSemanticPracticeLiteralPriorityAndCompare(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	semantic := f.draft()
	literal := f.draft()
	f.semantic(semantic, 1, PracticeCompare)
	f.publish(literal, 1, PracticeActive, "保留明确匹配")
	n := 0
	selectOne := func(context.Context, PracticeMatchInput) (int, error) { n++; return 1, nil }
	task, r := f.start("对账清单")
	p, err := f.s.AssignWorkerPracticeWithMatcher(ctx, r, task, "codex", selectOne)
	if err != nil || p == nil || p.ID != literal || n != 0 {
		t.Fatalf("phrase priority: %v %v", p, err)
	}
	f.review(f.deliver(r, "", nil), TaskOutcomeAccepted, "")
	task, r = f.start("检查银行和账本的差额")
	first, err := f.s.AssignWorkerPracticeWithMatcher(ctx, r, task, "codex", selectOne)
	if err != nil || n != 1 {
		t.Fatalf("first choice: %v %d", err, n)
	}
	if err := f.s.ReleaseWorkerRunClaim(ctx, r.ID, r.WorkerID, r.ClaimID); err != nil {
		t.Fatal(err)
	}
	next, err := f.s.AssignWorkerPracticeWithMatcher(ctx, f.claim(), task, "codex", selectOne)
	if err != nil || n != 1 || (first == nil) != (next == nil) {
		t.Fatalf("control changed or redrawn: %v %v %v", first, next, err)
	}
	f.count("worker_practice_trials WHERE arm IN ('control','treatment')", 1)
}
