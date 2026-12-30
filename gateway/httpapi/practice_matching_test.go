package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestPracticeMatchOnlySeesEligibleSummaries(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, _, err := db.CreateWorker(ctx, "私有代号", boss.ID)
	must(err)
	project, err := db.CreateProject(ctx, "隔离项目", "", boss.ID)
	must(err)
	create := func(title string) {
		t.Helper()
		_, err := db.CreateTask(ctx, &store.Task{Title: title, ProjectID: project.ID, AssigneeID: w.ID, AssignerID: boss.ID,
			Goal: "比较账表", Description: "token=secret-sample-12345", Acceptance: "附核查依据"})
		must(err)
	}
	create("旧业务原文")
	r, err := db.ClaimNextWorkerRun(ctx, w.ID)
	must(err)
	_, done, _, _, err := db.CompleteWorkerRun(ctx, r.ID, w.ID, r.ClaimID, "旧交付原文", "旧经验原文", workerproto.OutcomeSucceeded, nil, store.WorkerRunFinalization{ID: "base", Hash: "one"})
	must(err)
	_, _, err = db.ReviewTask(ctx, done.ID, done.Revision, boss.ID, store.TaskOutcomeAccepted, "私有意见")
	must(err)
	drafts, err := db.ListWorkerPractices(ctx, "pending", 10, 0)
	must(err)
	admin := newTeamClient(t, db, boss)
	endpoint := fmt.Sprintf("/api/admin/practices/%d", drafts[0].ID)
	admin.request("POST", endpoint, `{"action":"publish","revision":1,"mode":"active","semantic_match":true,"content":{"version":1,"trigger":"月末对账","summary":"核对两套财务记录","procedure":"检查币种并按到账日核算","constraints":"仅限当期"}}`, "", 200)
	if !strings.Contains(admin.request("GET", endpoint, "", "", 200), `"semantic_match":true`) {
		t.Fatal("lost matching policy")
	}
	engine := &practiceSuggestionEngine{text: `{"index":1}`}
	s := &Server{store: db, orch: chat.New(db, engine, tools.Deps{Store: db}, time.UTC, false, time.Minute)}
	worker := newTeamClient(t, db, w)
	worker.h = s.Handler()
	create("Compare the ledger to this period's bank statements")
	const next = "/api/worker/next?engine=codex&practice=v1&responses=v1"
	raw := worker.request("GET", next, "", "", 200)
	if len(engine.calls) != 1 || !strings.Contains(raw, "检查币种并按到账日核算") {
		t.Fatalf("matching calls %d, advice returned %t", len(engine.calls), strings.Contains(raw, "practice"))
	}
	q := engine.calls[0]
	if q.Mode != ai.TurnModeOneShot || !q.DisableSession || !q.JSONOutput || len(q.Tools) > 0 || q.SessionID != "practice_match" {
		t.Fatal("match request is not isolated")
	}
	for _, needle := range []string{"私有代号", "旧业务原文", "旧交付原文", "旧经验原文", "私有意见", "检查币种", "secret-sample", "隔离项目", "claim_id", "practice_id", "worker_id"} {
		if strings.Contains(q.UserText, needle) {
			t.Fatalf("unexpected model field: %s", needle)
		}
	}
	for _, needle := range []string{"Compare the ledger", "核对两套财务记录", "仅限当期", "附核查依据", "比较账表"} {
		if !strings.Contains(q.UserText, needle) {
			t.Fatalf("missing %s", needle)
		}
	}
	var msg struct {
		Run struct {
			ID    int64  `json:"id"`
			Claim string `json:"claim_id"`
		} `json:"run"`
	}
	must(json.Unmarshal([]byte(raw), &msg))
	must(db.ReleaseWorkerRunClaim(ctx, msg.Run.ID, w.ID, msg.Run.Claim))
	if second := worker.request("GET", next, "", "", 200); len(engine.calls) != 1 || !strings.Contains(second, "检查币种并按到账日核算") {
		t.Fatal("retry lost match or called the model again")
	}
	var tokens int
	must(db.Pool().QueryRow(ctx, "SELECT sum(input_tokens+output_tokens) FROM ai_usage WHERE user_id=$1 AND kind='practice_match' AND worker_attempt_id IS NULL", w.ID).Scan(&tokens))
	if tokens != 37 {
		t.Fatal("wrong billing attribution")
	}
}

func TestPracticeMatchRejectsInvalidChoicesAndSkipsBusyModel(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	engine := &practiceSuggestionEngine{}
	s := &Server{store: db, orch: chat.New(db, engine, tools.Deps{Store: db}, time.UTC, false, time.Minute)}
	choose := s.practiceMatcher(boss.ID)
	in := store.PracticeMatchInput{Title: "只审版面，无需核对账表", Options: []store.PracticeOption{{Index: 1, Summary: "核对账表"}}}
	for _, raw := range []string{`{}`, `{"index":1,"other":true}`, `{"index":1,"index":0}`, `{"index":2}`, `{"index":-1}`, `{"index":"1"}`, `{"index":1}{}`} {
		engine.text = raw
		if n, err := choose(t.Context(), in); n != 0 || !errors.Is(err, store.ErrInvalidPractice) {
			t.Fatalf("invalid response %q: %d %v", raw, n, err)
		}
	}
	engine.text = `{"index":0}`
	if n, err := choose(t.Context(), in); n != 0 || err != nil {
		t.Fatal("abstention failed")
	}
	before := len(engine.calls)
	sem := s.llmSemaphore()
	for range cap(sem) {
		sem <- struct{}{}
	}
	if n, err := choose(t.Context(), in); n != 0 || err != nil || len(engine.calls) != before {
		t.Fatal("saturated model should skip optional matching")
	}
}
