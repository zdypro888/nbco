package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestPlanWorkerDispatchUsesBoundedSemanticResult(t *testing.T) {
	user := &store.User{ID: 1, Status: store.UserActive, IsSuperadmin: true}
	workers := []*store.User{
		{ID: 2, Status: store.UserActive},
		{ID: 3, Status: store.UserActive},
		{ID: 4, Status: store.UserDisabled},
	}
	caps := map[int64]*store.WorkerCapability{
		2: {WorkerID: 2, Engine: "codex", Capabilities: []string{"code", "interactive-pty"}},
		3: {WorkerID: 3, Engine: "claude", Capabilities: []string{"pdf"}},
	}
	d := Deps{SubcallAI: func(_ context.Context, _ *store.User, req SubcallRequest) (string, error) {
		if req.Purpose != "worker_dispatch_match" || !strings.Contains(req.Prompt, `"worker_id":2`) {
			t.Fatalf("unexpected semantic dispatch request: %+v", req)
		}
		return `{"task_kind":"materials","scores":[{"worker_id":2,"score":9},{"worker_id":3,"score":-2},{"worker_id":999,"score":5}]}`, nil
	}}
	plan := planWorkerDispatch(context.Background(), d, user, "", []string{"整理一份资料"}, workers, caps)
	if plan.Kind != store.TaskKindMaterials || plan.Scores[2] != 5 || plan.Scores[3] != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	if _, exists := plan.Scores[999]; exists {
		t.Fatalf("unknown worker escaped candidate boundary: %+v", plan.Scores)
	}

	requested := planWorkerDispatch(context.Background(), d, user, store.TaskKindEngineering, []string{"任意说法"}, workers, caps)
	if requested.Kind != store.TaskKindEngineering {
		t.Fatalf("explicit kind was overwritten: %+v", requested)
	}
}

func TestPlanWorkerDispatchFallsBackWithoutLanguageRules(t *testing.T) {
	plan := planWorkerDispatch(context.Background(), Deps{}, &store.User{ID: 1}, "", []string{"任何自然语言"}, []*store.User{{ID: 2, Status: store.UserActive}}, nil)
	if plan.Kind != store.TaskKindGeneral || len(plan.Scores) != 0 {
		t.Fatalf("fallback = %+v", plan)
	}
}

func TestWorkerCandidateLessHasStableIdentityTieBreak(t *testing.T) {
	a := workerCandidate{w: &store.User{ID: 9}, rank: 20, open: 1, online: true, accepted: 2}
	b := workerCandidate{w: &store.User{ID: 3}, rank: 20, open: 1, online: true, accepted: 2}
	if workerCandidateLess(a, b) || !workerCandidateLess(b, a) {
		t.Fatalf("equal candidates must use stable worker ID order")
	}
}

func TestDispatchBatchBoundsAndFallback(t *testing.T) {
	workers := make([]*store.User, 101)
	for i := range workers {
		workers[i] = &store.User{ID: int64(i + 1), Status: store.UserActive}
	}
	calls := 0
	d := Deps{SubcallAI: func(ctx context.Context, _ *store.User, req SubcallRequest) (string, error) {
		calls++
		var in struct {
			Tasks   []dispatchJob
			Workers []json.RawMessage
		}
		_, raw, ok := strings.Cut(req.Prompt, "\n{\"tasks\":")
		if !ok || json.Unmarshal([]byte(`{"tasks":`+raw), &in) != nil || len(in.Tasks)*len(in.Workers) > 100 || len(in.Tasks) > 8 {
			t.Fatalf("unexpected batch for call %d", calls)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded matching")
		}
		if calls == 1 {
			return `{"plans":[{"index":2,"task_kind":"review"},{"index":2,"task_kind":"research"},{"index":0,"task_kind":"research"}]}`, nil
		}
		if calls == 2 {
			return "not JSON", nil
		}
		return "", errors.New("unavailable")
	}}
	u := &store.User{ID: 88}
	jobs := make([]dispatchJob, 16)
	jobs[1].Text = strings.Repeat("任", 3000)
	jobs[15].Kind = "engineering"
	got := planDispatchBatch(t.Context(), d, u, jobs, workers[:25], nil)
	if calls != 3 || got[1].Kind != "review" || got[5].Kind != "general" || got[15].Kind != "engineering" || jobs[1].Text != strings.Repeat("任", 3000) {
		t.Fatalf("fallback or batch indexing: %d, %+v", calls, got)
	}
	for _, tc := range []struct {
		size int
		kind string
		caps map[int64]*store.WorkerCapability
	}{
		{101, "", nil}, {1, "review", nil}, {2, "", map[int64]*store.WorkerCapability{1: {Engine: strings.Repeat("a", 65536)}}},
	} {
		p := planDispatchBatch(t.Context(), d, u, []dispatchJob{{Kind: tc.kind}}, workers[:tc.size], tc.caps)
		if calls != 3 || len(p) != 1 || p[0].Scores != nil {
			t.Fatalf("unnecessary or over-budget call: %+v", p)
		}
	}
}
