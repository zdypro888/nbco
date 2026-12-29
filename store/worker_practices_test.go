package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/workerproto"
)

type practiceFixture struct {
	t            *testing.T
	s            *Store
	boss, worker *User
	p            *Project
}

func newPracticeFixture(t *testing.T) *practiceFixture {
	s := openTestStore(t)
	boss := mkUser(t, s, "负责人", true)
	worker, _, err := s.CreateWorker(t.Context(), "报表助手", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &practiceFixture{t, s, boss, worker, mkProject(t, s, boss.ID)}
}

func (f *practiceFixture) claim() *WorkerRun {
	f.t.Helper()
	r, err := f.s.ClaimNextWorkerRun(f.t.Context(), f.worker.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *practiceFixture) start(title string) (*Task, *WorkerRun) {
	f.t.Helper()
	task := mkTask(f.t, f.s, f.p.ID, f.boss.ID, f.worker.ID, title, nil)
	return task, f.claim()
}

func (f *practiceFixture) deliver(r *WorkerRun, lesson string, used *bool) *Task {
	f.t.Helper()
	fin := testWorkerFinalization(r.ClaimID, "done")
	fin.PracticeUsed = used
	_, done, _, replayed, err := f.s.CompleteWorkerRun(f.t.Context(), r.ID, f.worker.ID, r.ClaimID,
		"任务原文与明细不应进入经验", lesson, workerproto.OutcomeSucceeded, nil, fin)
	if err != nil || replayed || done.Status != TaskDone {
		f.t.Fatalf("submit %v %v %v", done, replayed, err)
	}
	return done
}

func (f *practiceFixture) review(task *Task, outcome, note string) {
	f.t.Helper()
	if _, _, err := f.s.ReviewTask(f.t.Context(), task.ID, task.Revision, f.boss.ID, outcome, note); err != nil {
		f.t.Fatal(err)
	}
}

func (f *practiceFixture) draft() int64 {
	f.t.Helper()
	_, r := f.start("对账月报")
	f.review(f.deliver(r, "先核对合计和币种", nil), TaskOutcomeAccepted, "")
	var id int64
	if err := f.s.pool.QueryRow(f.t.Context(), "SELECT id FROM worker_practices ORDER BY id DESC LIMIT 1").Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *practiceFixture) publish(id, revision int64, mode, procedure string) {
	f.t.Helper()
	if err := f.s.DecideWorkerPractice(f.t.Context(), id, f.boss.ID, PracticeDecision{
		Revision: revision, Action: "publish", Mode: mode,
		Content: NewSkillContent("对账，Monthly Report", "财务检查", procedure, "只用当前数据"),
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *practiceFixture) count(table string, want int) {
	f.t.Helper()
	var n int
	if err := f.s.pool.QueryRow(f.t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != want {
		f.t.Fatalf("count(%s)=%d want %d: %v", table, n, want, err)
	}
}

func TestWorkerPracticeReviewAndFirstPass(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	task, r := f.start("对账月报")
	if err := f.s.AddProgress(ctx, task.ID, f.boss.ID, "🔍 验收未通过：伪造退回"); err != nil {
		t.Fatal(err)
	}
	f.review(f.deliver(r, "第一版的错误经验", nil), TaskOutcomeRejected, "先统一货币 <think>隐去</think> password=exampletest123")
	f.count("worker_practices", 0)
	f.review(f.deliver(f.claim(), "按币种分组", nil), TaskOutcomeAccepted, "")
	var id int64
	var original string
	if err := f.s.pool.QueryRow(ctx, "SELECT practice_id, content FROM worker_practice_versions").Scan(&id, &original); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"错误经验", "伪造退回", "exampletest123", "隐去", "任务原文"} {
		if strings.Contains(original, bad) {
			t.Fatalf("private or stale evidence in draft: %q", original)
		}
	}
	if !strings.Contains(original, "先统一货币") || !strings.Contains(original, "按币种分组") {
		t.Fatalf("missing formal evidence %s", original)
	}
	task, r = f.start("第二次对账")
	if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got != nil {
		t.Fatalf("draft leaked %v %v", got, err)
	}
	f.publish(id, 1, PracticeActive, "检查正负金额")
	got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin)
	if err != nil || got == nil || got.Version != 1 || got.ID != id || !strings.Contains(got.Text, "检查正负金额") ||
		!strings.Contains(got.Text, "只用当前数据") || strings.Contains(got.Text, "先统一货币") {
		t.Fatalf("bad release %v %v", got, err)
	}
	f.publish(id, 2, PracticeActive, "新的处理方法")
	used := true
	submitted := f.deliver(r, "", &used)
	f.review(submitted, TaskOutcomeRejected, "还要核实退款")
	if _, _, err := f.s.ReviewTask(ctx, submitted.ID, submitted.Revision, f.boss.ID, TaskOutcomeAccepted, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale review %v", err)
	}
	r = f.claim()
	if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got != nil {
		t.Fatalf("rework should not re-enter trial %v %v", got, err)
	}
	f.review(f.deliver(r, "", nil), TaskOutcomeAccepted, "")
	f.count("worker_practice_trials", 1)
	f.count("worker_practice_trials x JOIN task_progress p ON x.review_id=p.id WHERE x.used AND x.version=1 AND p.review_outcome='rejected'", 1)
	f.count("worker_practices", 2)
	f.count("knowledge", 0)
	drafts, err := f.s.ListWorkerPractices(ctx, PracticePending, 5, 0)
	if err != nil || len(drafts) != 1 {
		t.Fatalf("missing revision proposal: %v %v", drafts, err)
	}
	draft, err := f.s.WorkerPracticeByID(ctx, drafts[0].ID)
	if err != nil || draft.Feedback != "还要核实退款" || draft.Base == nil || draft.Base.ID != id || draft.Base.UsedVersion != 1 ||
		draft.Base.Version != 2 || draft.Base.Content.Procedure != "新的处理方法" {
		t.Fatalf("wrong basis for revision: %+v %v", draft, err)
	}
	op := PracticeDecision{Action: "revise", Revision: draft.Revision, Mode: PracticeCompare,
		BaseID: id, BaseRevision: draft.Base.Revision, Content: draft.Base.Content}
	op.Content.Procedure += "，同时复核退款"
	preview := PracticePreviewInput{Revision: op.Revision, Trigger: op.Content.Trigger, BaseID: id, BaseRevision: op.BaseRevision}
	// Neither the initial example nor the rejected task that produced this
	// correction is independent evidence for the proposed trigger.
	checkPreview := func(itemID int64, input PracticePreviewInput, version int) {
		t.Helper()
		got, err := f.s.PreviewWorkerPractice(ctx, itemID, input)
		if err != nil || got.Version != version || len(got.Samples) != 0 {
			t.Fatalf("revision preview included its own sources: %+v %v", got, err)
		}
	}
	checkPreview(draft.ID, preview, 2)
	stale := preview
	stale.Revision++
	if _, err := f.s.PreviewWorkerPractice(ctx, draft.ID, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted stale draft: %v", err)
	}
	unrelated := preview
	unrelated.BaseID++
	if _, err := f.s.PreviewWorkerPractice(ctx, draft.ID, unrelated); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted unrelated target: %v", err)
	}
	decide := func(want error) {
		t.Helper()
		if err := f.s.DecideWorkerPractice(ctx, draft.ID, f.boss.ID, op); !errors.Is(err, want) {
			t.Fatalf("revision: %v want %v", err, want)
		}
	}
	f.publish(id, draft.Base.Revision, PracticeActive, "另一个审核人更新了流程")
	if _, err := f.s.PreviewWorkerPractice(ctx, draft.ID, preview); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted stale base: %v", err)
	}
	decide(ErrConflict)
	f.count("worker_practices WHERE status='pending'", 1)
	op.BaseRevision++
	op.BaseID++
	decide(ErrConflict)
	op.BaseID = id
	decide(nil)
	decide(ErrConflict)
	current, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || current.Current.Version != 4 || current.Current.SourceDraftID == nil ||
		*current.Current.SourceDraftID != draft.ID || current.Status != PracticeCompare ||
		current.Current.Content.Procedure != op.Content.Procedure || len(current.Current.Stats) != 0 ||
		len(current.History) != 4 || len(current.History[2].Stats) != 1 || current.History[2].Stats[0].Rejected != 1 ||
		len(current.Reviews) != 1 || current.Reviews[0].Feedback != draft.Feedback {
		t.Fatalf("unexpected new version: %+v %v", current, err)
	}
	checkPreview(id, PracticePreviewInput{Revision: current.Revision, Trigger: op.Content.Trigger}, 4)
	merged, err := f.s.ListWorkerPractices(ctx, PracticeMerged, 5, 0)
	if err != nil || len(merged) != 1 || merged[0].MergedInto == nil || *merged[0].MergedInto != id ||
		merged[0].MergedVersion == nil || *merged[0].MergedVersion != 4 {
		t.Fatalf("missing link to new version: %v %v", merged, err)
	}
}

func TestWorkerPracticeRevisionRequiresReportedUse(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "先核对付款日期")
	no := false
	for _, used := range []*bool{nil, &no} {
		task, r := f.start("季度对账")
		if p, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || p == nil {
			t.Fatalf("not assigned %v %v", p, err)
		}
		f.review(f.deliver(r, "", used), TaskOutcomeRejected, "检查退款日期")
		f.review(f.deliver(f.claim(), "补充退款核对", nil), TaskOutcomeAccepted, "")
		items, err := f.s.ListWorkerPractices(ctx, PracticePending, 1, 0)
		if err != nil || len(items) != 1 {
			t.Fatalf("want an independent draft: %v %v", items, err)
		}
		p, err := f.s.WorkerPracticeByID(ctx, items[0].ID)
		if err != nil || p.Base != nil {
			t.Fatalf("unconfirmed use must not suggest a revision: %v %v", p, err)
		}
		op := PracticeDecision{Action: "revise", Revision: 1, Mode: PracticeActive, BaseID: id, BaseRevision: 2, Content: p.Current.Content}
		if err := f.s.DecideWorkerPractice(ctx, p.ID, f.boss.ID, op); !errors.Is(err, ErrConflict) {
			t.Fatalf("unconfirmed use allowed revision: %v", err)
		}
	}
}

func TestWorkerPracticeScopeAndRollback(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	if err := f.s.DecideWorkerPractice(ctx, id, f.worker.ID, PracticeDecision{Action: "reject", Revision: 1}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker decided %v", err)
	}
	f.publish(id, 1, PracticeActive, "第一版")
	f.publish(id, 2, PracticeActive, "第二版")
	decide := func(d PracticeDecision, want error) {
		t.Helper()
		if err := f.s.DecideWorkerPractice(ctx, id, f.boss.ID, d); !errors.Is(err, want) {
			t.Fatalf("decision %v: %v want %v", d, err, want)
		}
	}
	decide(PracticeDecision{Revision: 2, Action: "pause"}, ErrConflict)
	decide(PracticeDecision{Revision: 3, Action: "pause"}, nil)
	noMatch := func(task *Task, r *WorkerRun) {
		t.Helper()
		if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got != nil {
			t.Fatalf("unexpected %v %v", got, err)
		}
		f.review(f.deliver(r, "", nil), TaskOutcomeAccepted, "")
	}
	noMatch(f.start("最新对账"))
	decide(PracticeDecision{Revision: 4, Action: "restore", Mode: PracticeActive, Restore: 0}, ErrInvalidPractice)
	decide(PracticeDecision{Revision: 4, Action: "restore", Mode: PracticeActive, Restore: 1}, nil)
	noMatch(f.start("整理销售数据"))
	noMatch(mkTask(t, f.s, mkProject(t, f.s, f.boss.ID).ID, f.boss.ID, f.worker.ID, "最新对账", nil), f.claim())
	otherKind, err := f.s.CreateTask(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID, Title: "最新对账", Kind: TaskKindOperations})
	if err != nil {
		t.Fatal(err)
	}
	noMatch(otherKind, f.claim())
	other, _, err := f.s.CreateWorker(ctx, "另一名员工", f.boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.worker = other
	task, r := f.start("New monthly report")
	claimed := *r
	claimed.ClaimID = "stale"
	if got, err := f.s.AssignWorkerPractice(ctx, &claimed, task, workerproto.EngineBuiltin); err != nil || got != nil {
		t.Fatalf("stale claim %v %v", got, err)
	}
	got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin)
	if err != nil || got == nil || got.Version != 3 || !strings.Contains(got.Text, "第一版") {
		t.Fatalf("restore %v %v", got, err)
	}
	f.count("worker_practice_trials", 1)
	f.count("worker_practice_versions", 4)
}

func TestValidatePracticeContent(t *testing.T) {
	for _, c := range []SkillContent{
		NewSkillContent("ab", "摘要", "", ""),
		NewSkillContent("_,*", "摘要", "步骤", ""),
		NewSkillContent("ab", "摘要", "password=secret1234", ""),
		NewSkillContent("ab", "摘要", strings.Repeat("长", 1401), ""),
		NewSkillContent("ab", "摘要", "步骤", "<think>reasoning</think>"),
	} {
		if _, err := validatePracticeContent(c); !errors.Is(err, ErrInvalidPractice) {
			t.Fatalf("accepted %v: %v", c, err)
		}
	}
}

func TestWorkerPracticeFailedSubmissionIsNotDelivery(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对金额")
	for _, used := range []bool{true, false} {
		task, run := f.start("对账")
		if p, err := f.s.AssignWorkerPractice(ctx, run, task, workerproto.EngineBuiltin); err != nil || p == nil {
			t.Fatalf("assign: %v %v", p, err)
		}
		fin := testWorkerFinalization(run.ClaimID, "failed")
		fin.PracticeUsed = &used
		_, _, _, _, err := f.s.CompleteWorkerRun(ctx, run.ID, run.WorkerID, run.ClaimID,
			"本次执行未能交付", "", workerproto.OutcomeFailed, nil, fin)
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || len(p.Current.Stats) != 1 {
		t.Fatalf("load: %v %v", p, err)
	}
	got := p.Current.Stats[0]
	if got != (PracticeStats{Arm: "direct", Assigned: 2, Failed: 2}) {
		t.Fatalf("failed submissions counted as delivery evidence: %+v", got)
	}
	f.count("worker_practice_trials WHERE used IS NOT NULL", 2)
}

func TestWorkerPracticeLatestMatchedAttempt(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对金额")
	task, run := f.start("对账")
	match := func() {
		t.Helper()
		if p, err := f.s.AssignWorkerPractice(ctx, run, task, workerproto.EngineBuiltin); err != nil || p == nil {
			t.Fatalf("assign: %v %v", p, err)
		}
	}
	check := func(want PracticeStats) {
		t.Helper()
		want.Arm, want.Assigned = "direct", 1
		p, err := f.s.WorkerPracticeByID(ctx, id)
		if err != nil || len(p.Current.Stats) != 1 || p.Current.Stats[0] != want {
			t.Fatalf("want %+v, got %+v, %v", want, p, err)
		}
	}
	match()
	match() // Replaying the same claim is not a retry.
	check(PracticeStats{Claimed: 1})
	if err := f.s.ReleaseWorkerRunClaim(ctx, run.ID, run.WorkerID, run.ClaimID); err != nil {
		t.Fatal(err)
	}
	check(PracticeStats{Released: 1})
	run = f.claim()
	match()
	check(PracticeStats{Claimed: 1, Reclaimed: 1})
	if _, _, _, err := f.s.FailWorkerRun(ctx, run.ID, run.WorkerID, run.ClaimID, "暂时不可用",
		testWorkerFinalization(run.ClaimID, "fail")); err != nil {
		t.Fatal(err)
	}
	check(PracticeStats{RetryWait: 1, Reclaimed: 1})
	mustExec(t, f.s, "UPDATE worker_runs SET available_at=now() WHERE id=$1", run.ID)
	run = f.claim()
	match()
	used := false
	done := f.deliver(run, "", &used)
	check(PracticeStats{Delivered: 1, Reclaimed: 1, Reported: 1})
	f.review(done, TaskOutcomeRejected, "需要核对退款")
	check(PracticeStats{Delivered: 1, Reclaimed: 1, Reported: 1, Rejected: 1})
	f.count("worker_practice_trials", 1)
}

func TestWorkerPracticeUndeliveredAttempts(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对金额")
	start := func() (*Task, *WorkerRun) {
		t.Helper()
		task, run := f.start("对账")
		if p, err := f.s.AssignWorkerPractice(ctx, run, task, workerproto.EngineBuiltin); err != nil || p == nil {
			t.Fatalf("assign: %v %v", p, err)
		}
		return task, run
	}
	task, _ := start()
	if _, _, err := f.s.CancelTask(ctx, task.ID, "取消重复任务", nil); err != nil {
		t.Fatal(err)
	}
	_, blocked := start()
	if _, _, _, err := f.s.RequestWorkerRunInput(ctx, blocked.ID, blocked.WorkerID, blocked.ClaimID,
		"需要补充账单", testWorkerFinalization(blocked.ClaimID, "input")); err != nil {
		t.Fatal(err)
	}
	_, expired := start()
	mustExec(t, f.s, `UPDATE worker_runs SET claimed_at=now()-interval '4 hours' WHERE id=$1`, expired.ID)
	// An older worker can reclaim the run without enrolling in the trial.
	// Its later success must not hide the expired matched attempt.
	replacement := f.claim()
	if replacement.ID != expired.ID || replacement.ClaimID == expired.ClaimID {
		t.Fatal("expected a new claim on the expired run")
	}
	f.review(f.deliver(replacement, "", nil), TaskOutcomeAccepted, "")
	p, err := f.s.WorkerPracticeByID(ctx, id)
	want := PracticeStats{Arm: "direct", Assigned: 3, Cancelled: 1, AwaitingInput: 1, Expired: 1}
	if err != nil || len(p.Current.Stats) != 1 || p.Current.Stats[0] != want || len(p.Reviews) != 0 {
		t.Fatalf("want %+v, got %+v, %v", want, p, err)
	}
}

func TestWorkerPracticeCompareStableAndMeasured(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeCompare, "金额按币种汇总")
	task, r := f.start("对账复核")
	first, err := f.s.AssignWorkerPractice(ctx, r, task, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.ReleaseWorkerRunClaim(ctx, r.ID, r.WorkerID, r.ClaimID); err != nil {
		t.Fatal(err)
	}
	again := f.claim()
	got, err := f.s.AssignWorkerPractice(ctx, again, task, workerproto.EngineBuiltin)
	if err != nil || (first == nil) != (got == nil) {
		t.Fatalf("retry changed assignment %v %v %v", first, got, err)
	}
	used := true
	done := f.deliver(again, "", &used)
	mustExec(t, f.s, `INSERT INTO ai_usage(user_id,kind,input_tokens,output_tokens,worker_attempt_id)
		SELECT a.worker_id,'worker_llm',12,5,a.id FROM worker_run_attempts a CROSS JOIN generate_series(1,2)
		WHERE a.run_id=$1`, again.ID)
	f.review(done, TaskOutcomeAccepted, "已复核")
	items, err := f.s.ListWorkerPractices(ctx, PracticeCompare, 10, 0)
	if err != nil || len(items) != 1 || len(items[0].Current.Stats) != 1 {
		t.Fatalf("%+v %v", items, err)
	}
	stats := items[0].Current.Stats[0]
	if stats.Assigned != 1 || stats.Delivered != 1 || stats.Accepted != 1 || stats.Rejected != 0 || stats.Tokens != 34 || stats.TokenSamples != 1 ||
		(first == nil && (stats.Reported != 0 || stats.Arm != "control")) || (first != nil && (stats.Used != 1 || stats.Arm != "treatment")) {
		t.Fatalf("unexpected stats %+v", stats)
	}
	f.publish(id, 2, PracticeActive, "新版检查")
	view, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || len(view.History) != 2 || len(view.Current.Stats) != 0 || view.History[0].Stats[0] != stats ||
		len(view.Reviews) != 1 || view.Reviews[0].TaskID != task.ID || view.Reviews[0].Version != 1 {
		t.Fatalf("detail %+v %v", view, err)
	}
}

func TestWorkerPracticeScopedDelegation(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	create := func(scope string) (*Task, *WorkerRun) {
		t.Helper()
		task, err := f.s.CreateTaskWithWorkerRun(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID, Title: "整理对账工具"},
			WorkerRunSpec{Executor: workerproto.ExecutorAgent, ScopeKey: scope, ScopeType: "repo"})
		if err != nil {
			t.Fatal(err)
		}
		return task, f.claim()
	}
	_, r := create("repo:alpha")
	const sensitive = "wbc_12345678abcdef0123456789"
	f.review(f.deliver(r, "检查金额 "+sensitive, nil), TaskOutcomeAccepted, "")
	items, err := f.s.ListWorkerPractices(ctx, "pending", 10, 0)
	if err != nil || len(items) != 1 || items[0].ScopeKey != "repo:alpha" || strings.Contains(items[0].Current.Content.Procedure, sensitive) {
		t.Fatalf("source scope or redaction %v %v", items, err)
	}
	content := items[0].Current.Content
	if err := f.s.DecideWorkerPractice(ctx, items[0].ID, f.boss.ID, PracticeDecision{Action: "publish", Revision: 1, Mode: PracticeActive, Content: content}); !errors.Is(err, ErrInvalidPractice) {
		t.Fatalf("unresolved redaction accepted %v", err)
	}
	f.publish(items[0].ID, 1, PracticeActive, "核验小数精度")
	for _, scope := range []string{"repo:beta", "repo:alpha"} {
		task, run := create(scope)
		item, err := f.s.AssignWorkerPractice(ctx, run, task, workerproto.EngineBuiltin)
		if err != nil || (item != nil) != (scope == "repo:alpha") {
			t.Fatalf("scope %q got %v %v", scope, item, err)
		}
		f.review(f.deliver(run, "", nil), TaskOutcomeAccepted, "")
	}
}

func TestWorkerPracticePreviewMatchesOriginalInputsWithinScope(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "复核金额")
	const sensitive = "wbc_12345678abcdef0123456789"
	old, run := f.start("一月对账")
	f.review(f.deliver(run, "", nil), TaskOutcomeRejected, "退回意见提到库存")
	f.review(f.deliver(f.claim(), "", nil), TaskOutcomeAccepted, "")
	added, err := f.s.CreateTask(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID,
		Title: "销售汇总 " + sensitive, Goal: "复核库存", Description: "月底盘点，内部数据", Acceptance: "逐笔核验"})
	if err != nil {
		t.Fatal(err)
	}
	f.deliver(f.claim(), "", nil)
	both, run := f.start("APRIL MONTHLY REPORT")
	f.deliver(run, "", nil)
	miss, run := f.start("xx2025")
	f.deliver(run, "", nil)
	// These tasks have the same words but are outside the deployment scope.
	mkTask(t, f.s, mkProject(t, f.s, f.boss.ID).ID, f.boss.ID, f.worker.ID, "其他项目库存", nil)
	f.deliver(f.claim(), "", nil)
	if _, err := f.s.CreateTask(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID, AssigneeID: f.worker.ID,
		Kind: TaskKindOperations, Title: "其他种类库存"}); err != nil {
		t.Fatal(err)
	}
	f.deliver(f.claim(), "", nil)
	if _, err := f.s.CreateTaskWithWorkerRun(ctx, &Task{ProjectID: f.p.ID, AssignerID: f.boss.ID,
		AssigneeID: f.worker.ID, Title: "其他主题库存"}, WorkerRunSpec{Executor: workerproto.ExecutorAgent,
		ScopeType: "repo", ScopeKey: "repo:other"}); err != nil {
		t.Fatal(err)
	}
	f.deliver(f.claim(), "", nil)
	_, _ = f.start("尚未交付的库存")

	for _, trigger := range []string{"", "a", "对账、" + sensitive, strings.Repeat("长", 121), "甲乙、丙丁、戊己、庚辛、壬癸、账单、代办、退款、合计"} {
		if _, err := f.s.PreviewWorkerPractice(ctx, id, PracticePreviewInput{Revision: 2, Trigger: trigger}); !errors.Is(err, ErrInvalidPractice) {
			t.Fatalf("invalid trigger %q: %v", trigger, err)
		}
	}
	got, err := f.s.PreviewWorkerPractice(ctx, id, PracticePreviewInput{Revision: 2, Trigger: " 库存, 月底盘点，逐笔核验、Monthly  Report\nxx%25 "})
	if err != nil || got.Version != 1 || len(got.Samples) != 4 || len(got.Terms) != 5 {
		t.Fatalf("unexpected history: %+v %v", got, err)
	}
	for i, want := range []struct {
		task     *Task
		match    string
		previous bool
	}{{miss, "", false}, {both, "Monthly Report", true}, {added, "库存、月底盘点、逐笔核验", false}, {old, "", true}} {
		s := got.Samples[i]
		if s.TaskID != want.task.ID || strings.Join(s.Matches, "、") != want.match ||
			s.Previous != want.previous || strings.Contains(s.Title, sensitive) {
			t.Fatalf("unexpected preview item %d: %+v", i, s)
		}
	}
	f.count("worker_practice_trials", 0)
	f.count("worker_practices WHERE version=1 AND revision=2", 1)
}

func TestWorkerPracticePreviewSamplesBeforeFiltering(t *testing.T) {
	f := newPracticeFixture(t)
	id := f.draft()
	var latest int64
	for i := range 21 {
		title := "不相关"
		if i == 0 {
			title = "最早的对账"
		}
		task, run := f.start(title)
		f.deliver(run, "", nil)
		latest = task.ID
	}
	got, err := f.s.PreviewWorkerPractice(t.Context(), id, PracticePreviewInput{Revision: 1, Trigger: "对账"})
	if err != nil || len(got.Samples) != 20 || got.Samples[0].TaskID != latest {
		t.Fatalf("unexpected sample: %+v %v", got, err)
	}
	for _, s := range got.Samples {
		if s.Previous || len(s.Matches) != 0 {
			t.Fatalf("sample included a hit outside the window: %+v", s)
		}
	}
}

func TestWorkerPracticeRanksSpecificityThenFirstPass(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	a, b := f.draft(), f.draft()
	f.publish(a, 1, PracticeActive, "核对金额")
	assign := func(title string, id int64) *WorkerRun {
		t.Helper()
		task, r := f.start(title)
		got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin)
		if err != nil || got == nil || got.ID != id {
			t.Fatalf("wanted #%d, got %v %v", id, got, err)
		}
		return r
	}
	yes := true
	f.review(f.deliver(assign("首次对账", a), "", &yes), TaskOutcomeAccepted, "")
	f.publish(b, 1, PracticeActive, "核对日期")
	// The earlier release earned a win. The newer procedure has no evidence yet.
	f.review(f.deliver(assign("第二次对账", a), "", &yes), TaskOutcomeAccepted, "")
	op := PracticeDecision{Revision: 2, Action: "publish", Mode: PracticeActive,
		Content: NewSkillContent("渠道对账", "渠道", "按渠道分组", "")}
	if err := f.s.DecideWorkerPractice(ctx, b, f.boss.ID, op); err != nil {
		t.Fatal(err)
	}
	f.review(f.deliver(assign("月末渠道对账", b), "", &yes), TaskOutcomeAccepted, "")
	f.count("worker_practice_trials", 3)
	f.count("worker_practices", 2)
}

func TestWorkerPracticeAutomaticAcceptanceHasNoReviewEvidence(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对金额")
	task, r := f.start("自动验收的对账")
	if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got == nil {
		t.Fatalf("missing assignment: %v %v", got, err)
	}
	f.deliver(r, "不应凭自动验收生成草稿", nil)
	if _, _, err := f.s.AcceptTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	f.count("worker_practices", 1)
	f.count("worker_practice_trials WHERE review_id IS NOT NULL", 0)
	item, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || len(item.Current.Stats) != 1 || item.Current.Stats[0].Delivered != 1 ||
		item.Current.Stats[0].Accepted != 0 || item.Current.Stats[0].Reported != 0 || len(item.Reviews) != 0 {
		t.Fatalf("auto acceptance inflated evidence: %+v %v", item, err)
	}
}

func TestWorkerPracticeExcludesPartialCLITokens(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对日期")
	task, r := f.start("渠道对账")
	if got, err := f.s.AssignWorkerPractice(ctx, r, task, "codex"); err != nil || got == nil {
		t.Fatalf("expected CLI assignment: %v %v", got, err)
	}
	used := true
	done := f.deliver(r, "", &used)
	// A CLI can use a separate model but still ask the hub to review its result.
	mustExec(t, f.s, `INSERT INTO ai_usage(user_id,kind,input_tokens,output_tokens,worker_attempt_id)
		SELECT worker_id,'worker_llm',15,3,id FROM worker_run_attempts WHERE run_id=$1`, r.ID)
	f.review(done, TaskOutcomeAccepted, "")
	p, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || len(p.Current.Stats) != 1 {
		t.Fatalf("view %v %v", p, err)
	}
	got := p.Current.Stats[0]
	if got.Used != 1 || got.Accepted != 1 || got.TokenSamples != 0 || got.Tokens != 0 {
		t.Fatalf("partial CLI usage affected the mean: %+v", got)
	}
}

func TestWorkerPracticeUnusedAdviceDoesNotEarnCredit(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	a, b := f.draft(), f.draft()
	f.publish(a, 1, PracticeActive, "按月核对")
	no, yes := false, true
	for _, report := range []*bool{nil, &no} {
		task, r := f.start("对账")
		if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got == nil || got.ID != a {
			t.Fatalf("missing first option %v %v", got, err)
		}
		f.review(f.deliver(r, "", report), TaskOutcomeAccepted, "")
	}
	f.publish(b, 1, PracticeActive, "逐项核对")
	task, r := f.start("对账")
	if got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin); err != nil || got == nil || got.ID != b {
		t.Fatalf("not using the older advice rewarded it: %v %v", got, err)
	}
	f.review(f.deliver(r, "", &yes), TaskOutcomeAccepted, "")
	for _, id := range []int64{a, b} {
		p, err := f.s.WorkerPracticeByID(ctx, id)
		if err != nil || len(p.Current.Stats) != 1 {
			t.Fatalf("invalid stats: %v %v", p, err)
		}
		got := p.Current.Stats[0]
		if id == a && (got.Accepted != 2 || got.UsedReviewed != 0 || got.UsedAccepted != 0) ||
			id == b && (got.Accepted != 1 || got.UsedReviewed != 1 || got.UsedAccepted != 1) {
			t.Fatalf("mixed adoption and review denominators: %+v", got)
		}
	}
}

func TestWorkerPracticeRepeatedStepsStillCountWithoutNewDraft(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	id := f.draft()
	f.publish(id, 1, PracticeActive, "核对来源\n核对账期")
	yes := true
	for _, tc := range []struct {
		lesson     string
		wantDrafts int
	}{{"核对来源  核对账期", 0}, {"", 0}, {"核对来源 核对账期 另附币种", 1}} {
		task, r := f.start("支出对账")
		got, err := f.s.AssignWorkerPractice(ctx, r, task, workerproto.EngineBuiltin)
		if err != nil || got == nil {
			t.Fatalf("not assigned: %v %v", got, err)
		}
		if tc.lesson == "" {
			tc.lesson = got.Text
		}
		f.review(f.deliver(r, tc.lesson, &yes), TaskOutcomeAccepted, "")
		f.count("worker_practices WHERE status='pending'", tc.wantDrafts)
	}
	p, err := f.s.WorkerPracticeByID(ctx, id)
	if err != nil || len(p.Current.Stats) != 1 || p.Current.Stats[0].UsedAccepted != 3 {
		t.Fatalf("dropped a sample %v %v", p, err)
	}
}
