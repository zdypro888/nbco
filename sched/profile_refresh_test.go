package sched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// Run serially with NBCO_TEST_PG_DSN; all fixtures and fault injection stay in
// a private schema, leaving shared integration-test tables untouched.
func openSchedulerTestStore(t testing.TB) *store.Store {
	t.Helper()
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NBCO_TEST_PG_DSN is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := fmt.Sprintf("sched_fixture_%d", time.Now().UnixNano())
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("clean up test schema: %v", err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func TestProfileRefreshReclaimedRunPreservesActionState(t *testing.T) {
	ctx := t.Context()
	db := openSchedulerTestStore(t)
	admin, err := db.CreateUser(ctx, "profile-admin", true, store.Identity{
		Provider: "test", ExternalID: "profile-admin", ChatRef: "profile-admin",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name          string
		actionStarted bool
		result        string
		outcome       string
		failFacts     bool
	}{
		{name: "started_read_failure", actionStarted: true, failFacts: true},
		{name: "cached_result_read_failure", result: "saved profile report", outcome: store.AutomationOutcomeSucceeded, failFacts: true},
		{name: "started_cached_result_read_failure", actionStarted: true, result: "saved profile report", outcome: store.AutomationOutcomeSucceeded, failFacts: true},
		{name: "fresh_read_failure", failFacts: true},
		{name: "started_empty_facts", actionStarted: true},
		{name: "cached_result_empty_facts", result: "saved profile report", outcome: store.AutomationOutcomeSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Pool().Exec(ctx, "DELETE FROM automation_runs"); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			occurrence := now.Format("2006-01") + ":b01"
			_, expires := monthlyAutomationWindow(now, 0, 1)
			run, err := db.ClaimAutomationRunUntil(ctx, kvProfileRefresh, occurrence, admin.ID, now, expires)
			if err != nil {
				t.Fatal(err)
			}
			if tc.actionStarted {
				if err := db.BeginAutomationAction(ctx, run); err != nil {
					t.Fatal(err)
				}
			}
			if tc.result != "" {
				if err := db.PrepareAutomationResult(ctx, run, tc.result, tc.outcome, ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Pool().Exec(ctx, "UPDATE automation_runs SET claimed_at=$1", now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			if tc.failFacts {
				if _, err := db.Pool().Exec(ctx, "ALTER TABLE tasks RENAME TO profile_refresh_unavailable_tasks"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := db.Pool().Exec(ctx, "ALTER TABLE profile_refresh_unavailable_tasks RENAME TO tasks"); err != nil {
						t.Errorf("restore facts table: %v", err)
					}
				})
			}
			s := New(db, nil, &chat.Orchestrator{}, nil, "test", time.UTC, 0, 1)
			// Keep the dispatch synchronous and avoid invoking an AI backend.
			s.aiPool.sem <- struct{}{}
			s.maybeProfileRefresh(ctx)
			got, err := db.AutomationRunByKey(ctx, kvProfileRefresh, occurrence, admin.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "pending" || got.ClaimedAt != nil || got.Attempts != run.Attempts+1 {
				t.Fatalf("expected reclaimed run to be retried, got %+v", got)
			}
			if got.ActionStarted != tc.actionStarted || got.ResultText != tc.result || got.Outcome != tc.outcome {
				t.Fatalf("retry changed durable action state: %+v", got)
			}
			if tc.failFacts && !strings.HasPrefix(got.LastError, "构建画像盘点事实失败:") {
				t.Fatalf("expected facts read failure, got %q", got.LastError)
			}
			if !tc.failFacts && got.LastError != "AI 执行池满载" {
				t.Fatalf("expected recovery dispatch, got %q", got.LastError)
			}
		})
	}
}

func profileRoster(t *testing.T, db *store.Store, size int) *store.User {
	t.Helper()
	var admin *store.User
	for i := range size {
		name := fmt.Sprintf("member-%d", i+1)
		u, err := db.CreateUser(t.Context(), name, i == 0, store.Identity{Provider: "test", ExternalID: name})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			admin = u
			if _, err := db.IssueAPIToken(t.Context(), u.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	return admin
}

// A new scheduler on each tick also covers process restarts between batches.
func tickProfiles(t *testing.T, db *store.Store, ticks int) {
	t.Helper()
	for range ticks {
		s := New(db, notify.NewHubWithInbox(db, "telegram"), &chat.Orchestrator{}, nil, "web", time.UTC, 0, 1)
		s.maybeProfileRefresh(t.Context())
		s.aiPool.wait()
		s.sendPool.wait()
	}
}

func TestProfileRefreshEmptyBatchesStaySilent(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 31)
	tickProfiles(t, db, 9)
	assertProfileMessages(t, db, admin.ID, 0)
	var batches, receipts int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM notification_deliveries)
		FROM automation_runs WHERE automation_key=$1 AND occurrence_key LIKE '%:b%'
		AND status='done' AND outcome='no_change' AND attempts=1 AND NOT action_started`, kvProfileRefresh).Scan(&batches, &receipts); err != nil || batches != 6 || receipts != 0 {
		t.Fatalf("batches=%d receipts=%d err=%v", batches, receipts, err)
	}
}

// Only the language model is stubbed. Exercise the real restricted tool,
// assessor input, automation ledger, and inbox delivery end to end.
type profileEngine struct {
	target int64
	calls  int
}

func (*profileEngine) Name() string { return "profile-fixture" }
func (e *profileEngine) RunTurn(ctx context.Context, req *ai.TurnRequest) (*ai.TurnResult, error) {
	e.calls++
	if req.SessionID == "automation-assessment" {
		var input struct {
			Execution chat.AutomationExecution `json:"execution"`
		}
		if err := json.Unmarshal([]byte(req.UserText), &input); err != nil || input.Execution.SuccessfulActionCalls != 1 || len(input.Execution.Evidence) != 1 {
			return nil, errors.New("missing action evidence")
		}
		proof := input.Execution.Evidence[0].Result
		if !strings.Contains(proof, fmt.Sprintf(`"user_id":%d`, e.target)) || strings.Contains(proof, "private") {
			return nil, fmt.Errorf("unexpected tool evidence %s", proof)
		}
		return &ai.TurnResult{Text: `{"outcome":"succeeded","summary":"model prose must remain private"}`}, nil
	}
	for _, tool := range req.Tools {
		if tool.Name != "save_infos_on_user" {
			continue
		}
		args := json.RawMessage(fmt.Sprintf(`{"user_id":%d,"infos":["private note"]}`, e.target))
		result, err := tool.Handler(ctx, args)
		if err != nil {
			return nil, err
		}
		return &ai.TurnResult{Text: "updated", Steps: []ai.Step{{Kind: ai.StepToolCall, ToolName: tool.Name, Result: result, Args: args}}}, nil
	}
	return nil, errors.New("missing profile tool")
}

func TestProfileRefreshSendsOneVerifiedSummary(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 31)
	users, err := db.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	memberID := users[1].ID
	project, err := db.CreateProject(ctx, "fixture", "", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssignerID: admin.ID, AssigneeID: memberID, Title: "work"}); err != nil {
		t.Fatal(err)
	}
	engine := &profileEngine{target: memberID}
	orch := chat.New(db, engine, tools.Deps{Store: db}, time.UTC, false, time.Minute)
	s := New(db, notify.NewHubWithInbox(db, "telegram"), orch, nil, "web", time.UTC, 0, 1)
	for range 6 {
		s.maybeProfileRefresh(ctx)
		s.aiPool.wait()
		s.sendPool.wait()
	}
	if count, err := db.InboxUnread(ctx, admin.ID); err != nil || count != 0 || engine.calls != 2 {
		t.Fatalf("before summary unread=%d model calls=%d err=%v", count, engine.calls, err)
	}
	if items, err := db.ProfilesBy(ctx, memberID, admin.ID); err != nil || len(items) != 1 {
		t.Fatalf("committed profiles=%d err=%v", len(items), err)
	}
	tickProfiles(t, db, 4)
	assertProfileMessages(t, db, admin.ID, 1, "已更新 1 人的工作画像")
}

func assertProfileMessages(t *testing.T, db *store.Store, adminID int64, want int, parts ...string) {
	t.Helper()
	page, err := db.InboxPage(t.Context(), adminID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != want {
		t.Fatalf("notifications=%d want %d", len(page.Messages), want)
	}
	if want == 0 {
		return
	}
	body := page.Messages[0].Text
	for _, part := range append(parts, "月度人员盘点") {
		if !strings.Contains(body, part) {
			t.Fatalf("expected %q in %q", part, body)
		}
	}
	if strings.Contains(body, "private") || strings.Contains(body, "本批次") || strings.Count(body, "月度人员盘点") != 1 {
		t.Fatalf("batch detail in summary %q", body)
	}
}

func profileRunFixture(t *testing.T, db *store.Store, admin int64, suffix, outcome, text string, pending bool) *store.AutomationRun {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	run, err := db.ClaimAutomationRun(ctx, kvProfileRefresh, now.Format("2006-01")+":"+suffix, admin, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.PrepareAutomationResult(ctx, run, text, outcome, ""); err != nil {
		t.Fatal(err)
	}
	if pending {
		err = db.RetryAutomationRun(ctx, run, "fixture backoff")
	} else {
		err = db.CompleteAutomationRun(ctx, run)
	}
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestProfileRefreshWaitsForAllBatches(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 19)
	first := profileRunFixture(t, db, admin.ID, "b01", store.AutomationOutcomeSucceeded, `{"updated_user_ids":[1,2,1]}`, true)
	profileRunFixture(t, db, admin.ID, "b02", store.AutomationOutcomeUncertain, "private details", false)
	profileRunFixture(t, db, admin.ID, "b03", store.AutomationOutcomeFailed, "private details", false)
	tickProfiles(t, db, 3)
	assertProfileMessages(t, db, admin.ID, 0)
	if _, err := db.AutomationRunByKey(ctx, kvProfileRefresh, time.Now().UTC().Format("2006-01")+":summary", admin.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("premature summary %v", err)
	}
	if _, err := db.Pool().Exec(ctx, "UPDATE automation_runs SET available_at=now() WHERE occurrence_key=$1", first.OccurrenceKey); err != nil {
		t.Fatal(err)
	}
	tickProfiles(t, db, 4)
	assertProfileMessages(t, db, admin.ID, 1, "已更新 2 人", "未确认", "成员编号 #7", "未完成", "成员编号 #13")
}

func TestProfileRefreshUpgradeExcludesOldDeliveries(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 31)
	other, err := db.CreateUser(ctx, "second admin", true, store.Identity{Provider: "test", ExternalID: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.IssueAPIToken(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{admin.ID, other.ID} {
		for i := 1; i <= 6; i++ {
			outcome := store.AutomationOutcomeNoChange
			if i == 1 || id == other.ID && i <= 3 {
				outcome = store.AutomationOutcomeUncertain
			}
			if id == other.ID && i == 4 {
				outcome = store.AutomationOutcomeFailed
			}
			r := profileRunFixture(t, db, id, fmt.Sprintf("b%02d", i), outcome, "private", false)
			if id == other.ID && i > 3 {
				continue
			}
			key := "scheduler:" + automationExecutionKey(r)
			if _, fresh, err := db.BeginNotificationDelivery(ctx, key, id, "legacy"); err != nil || !fresh {
				t.Fatalf("legacy receipt %v", err)
			}
			switch {
			case id == other.ID && i == 2: // interrupted before ack
			case id == other.ID && i == 3:
				if err := db.MarkNotificationDeliveryFailed(ctx, key, "ambiguous"); err != nil {
					t.Fatal(err)
				}
			default:
				if err := db.MarkNotificationDeliveryDelivered(ctx, key, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	tickProfiles(t, db, 4)
	assertProfileMessages(t, db, admin.ID, 0)
	assertProfileMessages(t, db, other.ID, 1, "未完成", "成员编号 #19")
	page, err := db.InboxPage(ctx, other.ID, 0)
	if err != nil || strings.Contains(page.Messages[0].Text, "未确认") {
		t.Fatal("repeated a legacy attempt")
	}
}

func TestProfileRefreshReusesFrozenSummaryAfterInterruption(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 1)
	profileRunFixture(t, db, admin.ID, "b01", store.AutomationOutcomeFailed, "private", false)
	const body = "月度人员盘点 · frozen"
	run := profileRunFixture(t, db, admin.ID, "summary", store.AutomationOutcomeSucceeded, body, true)
	n := notify.NewHubWithInbox(db, "telegram")
	if result, err := notify.SendOnce(ctx, db, n, "scheduler:"+automationExecutionKey(run), admin.ID, body); err != nil || !result.Delivered {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, "UPDATE automation_runs SET available_at=now() WHERE occurrence_key=$1", run.OccurrenceKey); err != nil {
		t.Fatal(err)
	}
	tickProfiles(t, db, 3)
	assertProfileMessages(t, db, admin.ID, 1, "frozen")
	got, err := db.AutomationRunByKey(ctx, kvProfileRefresh, run.OccurrenceKey, admin.ID)
	if err != nil || got.Status != "done" || got.ResultText != body || got.Attempts != 2 {
		t.Fatalf("resumed summary %+v err=%v", got, err)
	}
}

func TestProfileRefreshReceiptRequiresConfirmedChanges(t *testing.T) {
	step := chat.AutomationToolEvidence{Tool: "save_infos_on_user", Effect: ai.ToolEffectWrite, Result: `{"status":"succeeded","data":{"user_id":42,"author_id":11,"operation":"replace","saved_count":2,"changed":false}}`}
	exec := chat.AutomationExecution{SuccessfulActionCalls: 1, Evidence: []chat.AutomationToolEvidence{step}}
	if _, outcome, _ := profileWriteResult(11, exec); outcome != store.AutomationOutcomeNoChange {
		t.Fatalf("unchanged receipt produced %q", outcome)
	}
	if _, outcome, _ := profileWriteResult(12, exec); outcome != store.AutomationOutcomeUncertain {
		t.Fatalf("wrong author produced %q", outcome)
	}
	exec.SuccessfulActionCalls++
	if _, outcome, _ := profileWriteResult(11, exec); outcome != store.AutomationOutcomeUncertain {
		t.Fatalf("missing receipt produced %q", outcome)
	}
}

func TestProfileRefreshConcurrentSummary(t *testing.T) {
	ctx, db := t.Context(), openSchedulerTestStore(t)
	admin := profileRoster(t, db, 7)
	profileRunFixture(t, db, admin.ID, "b01", store.AutomationOutcomeSucceeded, `{"updated_user_ids":[1,2]}`, false)
	profileRunFixture(t, db, admin.ID, "b02", store.AutomationOutcomeSucceeded, `{"updated_user_ids":[7]}`, false)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			s := New(db, notify.NewHubWithInbox(db, "telegram"), &chat.Orchestrator{}, nil, "web", time.UTC, 0, 1)
			s.maybeProfileRefresh(ctx)
			s.sendPool.wait()
		})
	}
	wg.Wait()
	assertProfileMessages(t, db, admin.ID, 1, "已更新 3 人")
}
