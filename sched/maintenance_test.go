package sched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// The contenders deliberately request different occurrences and subjects.
// A unique key on a single occurrence cannot provide this guarantee.
func TestMaintenanceSerialClaims(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	now := time.Now().UTC()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			<-start
			_, err := db.ClaimMaintenanceRun(ctx, "same-job", fmt.Sprintf("batch-%d", i), int64(i), now, now.Add(time.Hour))
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	var claims, attempts int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*),sum(attempts) FROM automation_runs WHERE automation_key='same-job'`).Scan(&claims, &attempts); err != nil || claims != 1 || attempts != 1 {
		t.Fatalf("claims=%d attempts=%d err=%v", claims, attempts, err)
	}
	if _, err := db.ClaimMaintenanceRun(ctx, "another-job", "a", 1, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimMaintenanceRun(ctx, "same-job", "later", 1, now.Add(15*time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatalf("stale lease blocked progress: %v", err)
	}
}

func maintenanceMonth() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month()+1, 3, 9, 0, 0, 0, time.UTC)
}

func tickMaintenance(t *testing.T, db *store.Store, local time.Time, job maintenanceJob, ticks int) {
	t.Helper()
	for range ticks {
		s := New(db, notify.NewHubWithInbox(db, "telegram"), &chat.Orchestrator{}, nil, "web", time.UTC, 0, 1)
		s.monthlyMaintenance(t.Context(), local, job)
		s.aiPool.wait()
		s.sendPool.wait()
	}
}

func TestMaintenanceClosedCycleStopsDiscoveryAndScoring(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 1)
	local := maintenanceMonth()
	s := New(db, nil, &chat.Orchestrator{}, nil, "web", time.UTC, 0, 1)
	job := s.knowledgeJob()
	load := job.load
	loads := 0
	job.load = func(ctx context.Context, scope int64) ([]int64, error) { loads++; return load(ctx, scope) }
	tickMaintenance(t, db, local, job, 1)
	candidate := reviewFixture(t, db, admin.ID, 1)
	tickMaintenance(t, db, local, job, 3)
	r, err := db.AutomationRunByKey(ctx, job.key, local.Format("2006-01")+":summary", 0)
	if err != nil || r.Outcome != store.AutomationOutcomeNoChange || r.Attempts != 1 || !r.Terminal() || loads != 1 {
		t.Fatalf("closed cycle rediscovered candidates: %+v loads=%d err=%v", r, loads, err)
	}
	// The next cycle may include the new candidate. Exhausted capacity
	// must not consume an attempt or write a score before the claim.
	s.aiPool.sem <- struct{}{}
	s.monthlyMaintenance(ctx, local.AddDate(0, 1, 0), job)
	s.aiPool.wait()
	s.sendPool.wait()
	cur, err := db.LearningCandidateByID(ctx, candidate.ID)
	if err != nil || !cur.UpdatedAt.Equal(candidate.UpdatedAt) || loads != 2 {
		t.Fatalf("unclaimed candidate changed: %+v loads=%d err=%v", cur, loads, err)
	}
	var count int
	if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM automation_runs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("busy slot spent an attempt %d %v", count, err)
	}
	assertProfileMessages(t, db, admin.ID, 0)
}

func reviewFixture(t *testing.T, db *store.Store, author int64, i int) *store.LearningCandidate {
	t.Helper()
	c, err := db.CreateLearningCandidate(t.Context(), store.LearningCandidateInput{
		Kind: store.LearningKindKnowledge, MemoryClass: store.LearningMemoryDurable,
		Title: fmt.Sprintf("fixture %d", i), Content: fmt.Sprintf("private evidence %d", i), CreatedBy: &author,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestKnowledgeMaintenanceUsesFixedIDsAndOneCompanyReport(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 1)
	local := maintenanceMonth()
	month := local.Format("2006-01")
	job := New(db, nil, nil, nil, "web", time.UTC, 0, 1).knowledgeJob()
	var ids []int64
	for i := range knowledgeRefreshBatchSize + 1 {
		ids = append(ids, reviewFixture(t, db, admin.ID, i).ID)
	}
	_, expires := monthlyAutomationWindow(local, 0, job.firstDay)
	if _, err := db.GetOrCreateAutomationSnapshot(ctx, job.key, month, 0, job.itemKind, ids, expires); err != nil {
		t.Fatal(err)
	}
	first := job.batchKey(month, 1, ids[:knowledgeRefreshBatchSize])
	r, err := db.ClaimAutomationRun(ctx, job.key, first, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PrepareAutomationResult(ctx, r, "private result", store.AutomationOutcomeNoChange, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteAutomationRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	// Removing one early candidate must not reshape or re-run the first batch.
	if _, err := db.Pool().Exec(ctx, "DELETE FROM learning_candidates WHERE id=$1", ids[0]); err != nil {
		t.Fatal(err)
	}
	before, err := db.LearningCandidateByID(ctx, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RejectLearningCandidate(ctx, ids[len(ids)-1], admin.ID); err != nil {
		t.Fatal(err)
	}
	tickMaintenance(t, db, local, job, 4)
	after, err := db.LearningCandidateByID(ctx, ids[1])
	if err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("terminal batch was scored again")
	}
	page, err := db.InboxPage(ctx, admin.ID, 0)
	if err != nil || len(page.Messages) != 1 || !strings.Contains(page.Messages[0].Text, "归档 1 条") || strings.Contains(page.Messages[0].Text, "private") {
		t.Fatalf("company report %+v %v", page, err)
	}
	// A different first active admin must not create another company cycle.
	other, err := db.CreateUser(ctx, "replacement", true, store.Identity{Provider: "test", ExternalID: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.IssueAPIToken(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, "UPDATE users SET is_superadmin=false WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	tickMaintenance(t, db, local, job, 3)
	assertProfileMessages(t, db, other.ID, 0)
	var runs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM automation_runs WHERE automation_key=$1`, job.key).Scan(&runs); err != nil || runs != 3 {
		t.Fatalf("expected exactly two batches and one summary, got %d err=%v", runs, err)
	}
}

func TestMaintenanceRejectsInvalidWriteScope(t *testing.T) {
	for _, invalid := range []string{"missing_tools", "outside_snapshot", "blank_objective"} {
		t.Run(invalid, func(t *testing.T) {
			ctx, db := t.Context(), openSchedulerTestStore(t)
			admin := profileRoster(t, db, 1)
			candidate := reviewFixture(t, db, admin.ID, 1)
			local := maintenanceMonth()
			job := New(db, nil, nil, nil, "web", time.UTC, 0, 1).knowledgeJob()
			switch invalid {
			case "missing_tools":
				job.allowedTools = nil
			case "outside_snapshot":
				job.prepare = func(context.Context, *store.User, []int64, int) (string, []store.AutomationItem, error) {
					return "private", []store.AutomationItem{{ID: candidate.ID + 1}}, nil
				}
			case "blank_objective":
				job.prepare = func(context.Context, *store.User, []int64, int) (string, []store.AutomationItem, error) {
					return " ", []store.AutomationItem{{ID: candidate.ID}}, nil
				}
			}
			tickMaintenance(t, db, local, job, 4)
			key := job.batchKey(local.Format("2006-01"), 1, []int64{candidate.ID})
			run, err := db.AutomationRunByKey(ctx, job.key, key, 0)
			if err != nil || run.Attempts != 1 || run.ActionStarted || run.Outcome != store.AutomationOutcomeFailed {
				t.Fatalf("invalid input crossed action boundary: %+v %v", run, err)
			}
			after, err := db.LearningCandidateByID(ctx, candidate.ID)
			if err != nil || !after.UpdatedAt.Equal(candidate.UpdatedAt) {
				t.Fatal("malformed job changed candidate")
			}
			page, err := db.InboxPage(ctx, admin.ID, 0)
			if err != nil || len(page.Messages) != 1 || !strings.Contains(page.Messages[0].Text, "未完成") ||
				!strings.Contains(page.Messages[0].Text, fmt.Sprintf("候选编号 #%d", candidate.ID)) || strings.Contains(page.Messages[0].Text, "private") {
				t.Fatalf("expected one scoped warning: %+v %v", page, err)
			}
		})
	}
}

func TestKnowledgeMaintenanceRespectsHistoricalOwner(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	profileRoster(t, db, 1)
	former, err := db.CreateUser(ctx, "former", false, store.Identity{Provider: "test", ExternalID: "former"})
	if err != nil {
		t.Fatal(err)
	}
	job := New(db, nil, nil, nil, "web", time.UTC, 0, 1).knowledgeJob()
	local := maintenanceMonth()
	summary, err := db.ClaimAutomationRun(ctx, job.key, local.Format("2006-01")+":summary", former.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PrepareAutomationResult(ctx, summary, "private", store.AutomationOutcomeSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteAutomationRun(ctx, summary); err != nil {
		t.Fatal(err)
	}
	job.load = func(context.Context, int64) ([]int64, error) {
		t.Error("cycle with a legacy report tried to discover input")
		return nil, nil
	}
	tickMaintenance(t, db, local, job, 2)
	if _, err := db.AutomationRunByKey(ctx, job.key, summary.OccurrenceKey, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("created another company report: %v", err)
	}
}

// Exercise the same chat tool selection, handler, assessor and notification
// path as a real run. A pending candidate alone must never trigger a report.
type knowledgeReviewEngine struct {
	target int64
	reject bool
	calls  int
}

func (*knowledgeReviewEngine) Name() string { return "knowledge-fixture" }
func (e *knowledgeReviewEngine) RunTurn(ctx context.Context, req *ai.TurnRequest) (*ai.TurnResult, error) {
	e.calls++
	if req.SessionID == "automation-assessment" {
		if e.reject {
			if !strings.Contains(strings.ReplaceAll(req.UserText, `\`, ""), fmt.Sprintf(`"candidate_id":%d`, e.target)) {
				return nil, errors.New("missing machine-readable candidate receipt")
			}
			return &ai.TurnResult{Text: `{"outcome":"succeeded","summary":"private"}`}, nil
		}
		return &ai.TurnResult{Text: `{"outcome":"no_change","summary":"private"}`}, nil
	}
	var reject ai.Tool
	for _, tool := range req.Tools {
		switch tool.Name {
		case "reject_learning_candidate":
			reject = tool
		case "approve_learning_candidate", "search_context":
		default:
			return nil, fmt.Errorf("unexpected tool %s", tool.Name)
		}
	}
	if len(req.Tools) != 3 || reject.Handler == nil {
		return nil, errors.New("missing review tools")
	}
	if !e.reject {
		return &ai.TurnResult{Text: "private"}, nil
	}
	args := json.RawMessage(fmt.Sprintf(`{"id":%d}`, e.target))
	result, err := reject.Handler(ctx, args)
	if err != nil {
		return nil, err
	}
	return &ai.TurnResult{Text: "private", Steps: []ai.Step{{Kind: ai.StepToolCall, ToolName: reject.Name, Result: result, Args: args}}}, nil
}

func TestKnowledgeMaintenanceUsesRestrictedToolset(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject=%t", reject), func(t *testing.T) {
			ctx, db := t.Context(), openSchedulerTestStore(t)
			admin := profileRoster(t, db, 1)
			candidate := reviewFixture(t, db, admin.ID, 1)
			engine := &knowledgeReviewEngine{target: candidate.ID, reject: reject}
			orch := chat.New(db, engine, tools.Deps{Store: db}, time.UTC, false, time.Minute)
			s := New(db, notify.NewHubWithInbox(db, "telegram"), orch, nil, "web", time.UTC, 0, 1)
			local, job := maintenanceMonth(), s.knowledgeJob()
			s.monthlyMaintenance(ctx, local, job)
			s.aiPool.wait()
			s.sendPool.wait()
			if n, err := db.InboxUnread(ctx, admin.ID); err != nil || n != 0 || engine.calls != 2 {
				t.Fatalf("before summary unread=%d model calls=%d err=%v", n, engine.calls, err)
			}
			tickMaintenance(t, db, local, job, 3)
			want, status := 0, store.LearningStatusPending
			if reject {
				want, status = 1, store.LearningStatusRejected
			}
			got, err := db.LearningCandidateByID(ctx, candidate.ID)
			if err != nil || got.Status != status {
				t.Fatalf("candidate status %+v err=%v", got, err)
			}
			page, err := db.InboxPage(ctx, admin.ID, 0)
			if err != nil || len(page.Messages) != want || reject && (!strings.Contains(page.Messages[0].Text, "归档 1 条") || strings.Contains(page.Messages[0].Text, "private")) {
				t.Fatalf("expected %d scoped messages: %+v err=%v", want, page, err)
			}
		})
	}
}

func TestMaintenanceVersionsCommitWithResult(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	const key = "fixture"
	item := store.AutomationItem{ID: 7, Version: "v1"}
	now := time.Now().UTC()
	stale, err := db.ClaimAutomationRun(ctx, key, "first", 1, now.Add(-15*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := db.ClaimAutomationRun(ctx, key, "first", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PrepareAutomationResult(ctx, stale, "late", store.AutomationOutcomeSucceeded, "", item); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("accepted stale result: %v", err)
	}
	// An invalid version row must roll back both the result and other reviews.
	if err := db.PrepareAutomationResult(ctx, fresh, "bad", store.AutomationOutcomeSucceeded, "", item, store.AutomationItem{ID: -1, Version: "invalid"}); err == nil {
		t.Fatal("expected validation failure")
	}
	r, err := db.AutomationRunByKey(ctx, key, "first", 1)
	if err != nil || r.ResultText != "" {
		t.Fatalf("result committed without versions %+v %v", r, err)
	}
	var count int
	if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM automation_item_reviews").Scan(&count); err != nil || count != 0 {
		t.Fatalf("uncommitted input suppressed work: %d %v", count, err)
	}
	if err := db.PrepareAutomationResult(ctx, fresh, "checked", store.AutomationOutcomeNoChange, "", item); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteAutomationRun(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{store.AutomationOutcomeUncertain, store.AutomationOutcomeFailed} {
		later, err := db.ClaimAutomationRun(ctx, key, outcome, 1, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PrepareAutomationResult(ctx, later, "attention", outcome, "", store.AutomationItem{ID: 7, Version: "v2"}); err != nil {
			t.Fatal(err)
		}
		if err := db.CompleteAutomationRun(ctx, later); err != nil {
			t.Fatal(err)
		}
	}
	var version string
	if err := db.Pool().QueryRow(ctx, "SELECT input_version FROM automation_item_reviews WHERE automation_key=$1 AND subject_id=1 AND item_id=7", key).Scan(&version); err != nil || version != "v1" {
		t.Fatalf("unverified result advanced version: %s %v", version, err)
	}
}
