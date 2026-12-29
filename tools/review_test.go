package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerproto"
)

func TestDelegateReviewCarriesExecutionScopeAndEvidence(t *testing.T) {
	s := openToolsTestStore(t)
	ctx := context.Background()
	boss := mkToolsUser(t, s, "boss", true)
	executor, _, err := s.CreateWorker(ctx, "executor", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, _, err := s.CreateWorker(ctx, "reviewer", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	pj := mkToolsProject(t, s, boss.ID)
	input, err := s.CreateFile(ctx, &store.File{
		Source: "test", OriginalName: "input.txt", MIMEType: "text/plain",
		SHA256: "review-input", StoragePath: "re/review-input", CreatedBy: &boss.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTaskWithFileAttachmentsAndWorkerRun(ctx, &store.Task{
		ProjectID: pj.ID, AssignerID: boss.ID, AssigneeID: executor.ID,
		Title: "implement feature", Acceptance: "tests pass",
	}, []int64{input.ID}, "source input", store.WorkerRunSpec{
		Executor: workerproto.ExecutorAgent, ScopeType: "repo",
		ScopeKey: "repo:product", ScopeTitle: "Product repository",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.ClaimNextWorkerRun(ctx, executor.ID)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := s.CreateFile(ctx, &store.File{
		Source: "test", OriginalName: "result.txt", MIMEType: "text/plain",
		SHA256: "review-result", StoragePath: "re/review-result", CreatedBy: &executor.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddWorkerArtifact(ctx, run.ID, executor.ID, run.ClaimID, artifact.ID, "", "delivery"); err != nil {
		t.Fatal(err)
	}
	if _, completed, _, _, err := s.CompleteWorkerRun(ctx, run.ID, executor.ID, run.ClaimID,
		"implemented", "", workerproto.OutcomeSucceeded, nil,
		store.WorkerRunFinalization{ID: "review-source-final", Hash: "review-source-hash"}); err != nil || completed.Status != store.TaskDone {
		t.Fatalf("complete source task: task=%+v err=%v", completed, err)
	}

	out := callToolByName(t, reviewTools(Deps{Store: s, TZ: time.UTC}, boss), "delegate_review", map[string]any{
		"task_id": task.ID, "reviewer_id": reviewer.ID,
	})
	if !strings.Contains(out, "已委派") {
		t.Fatalf("delegate_review output = %q", out)
	}
	reviews, err := s.TasksOfAssignee(ctx, reviewer.ID, true)
	if err != nil || len(reviews) != 1 {
		t.Fatalf("review tasks = %+v err=%v", reviews, err)
	}
	if reviews[0].Kind != store.TaskKindReview {
		t.Fatalf("review and implementation must not share practice selection: %q", reviews[0].Kind)
	}
	reviewRun, err := s.LatestWorkerRunForTask(ctx, reviews[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if reviewRun.ScopeType != "repo" || reviewRun.ScopeKey != "repo:product" || reviewRun.ScopeTitle != "Product repository" {
		t.Fatalf("review execution lost source scope: %+v", reviewRun)
	}
	files, err := s.TaskFileAttachments(ctx, reviews[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, file := range files {
		seen[file.ID] = true
	}
	if !seen[input.ID] || !seen[artifact.ID] {
		t.Fatalf("review evidence incomplete: files=%+v", files)
	}
}

func TestDelegateReviewIncludesLongFeedbackDespiteNewerLogs(t *testing.T) {
	db, ctx := openToolsTestStore(t), t.Context()
	boss := mkToolsUser(t, db, "boss", true)
	member := mkToolsUser(t, db, "member", false)
	reviewer := mkToolsUser(t, db, "reviewer", false)
	project := mkToolsProject(t, db, boss.ID)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssignerID: boss.ID, AssigneeID: member.ID, Title: "整理资料"})
	must(err)
	submitted, _, err := db.SubmitTaskBy(ctx, task.ID, member.ID)
	must(err)
	note := strings.Repeat("核", 11994) + "\n请核对链接"
	_, _, err = db.ReviewTask(ctx, task.ID, submitted.Revision, boss.ID, store.TaskOutcomeRejected, note)
	must(err)
	must(db.AddProgress(ctx, task.ID, member.ID, "很早的记录不应占用窗口"))
	_, err = db.Pool().Exec(ctx, `INSERT INTO task_progress (task_id,author_id,content)
		SELECT $1,$2,'一般进度' FROM generate_series(1,50)`, task.ID, member.ID)
	must(err)
	must(db.AddProgress(ctx, task.ID, member.ID, "最新完成汇报"))
	_, _, err = db.SubmitTaskBy(ctx, task.ID, member.ID)
	must(err)
	result := callToolByName(t, reviewTools(Deps{Store: db, TZ: time.UTC}, boss), "delegate_review", map[string]any{
		"task_id": task.ID, "reviewer_id": reviewer.ID,
	})
	reviews, err := db.TasksOfAssignee(ctx, reviewer.ID, true)
	must(err)
	if len(reviews) != 1 {
		t.Fatalf("missing delegated task: %.80s", result)
	}
	brief := reviews[0].Description
	if !strings.Contains(brief, note) || !strings.Contains(brief, "最新完成汇报") || strings.Contains(brief, "很早的记录") || strings.Count(brief, "一般进度") != reviewBriefMaxProgress-1 {
		t.Fatal("expected an intact decision and the most recent progress only")
	}
}
