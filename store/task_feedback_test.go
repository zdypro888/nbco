package store

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/zdypro888/nbco/workerproto"
)

func TestRecentWorkerHistoryKeepsDirectExecutionSeparate(t *testing.T) {
	db, ctx := openTestStore(t), t.Context()
	owner := mkUser(t, db, "admin", true)
	worker, _, err := db.CreateWorker(ctx, "runner", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec := WorkerRunSpec{WorkerID: worker.ID, RequestedBy: owner.ID, Executor: workerproto.ExecutorCommand,
		Input: json.RawMessage(`{"command":"true"}`), Title: "direct", ScopeType: "ops", ScopeKey: "ops:history"}
	run, err := db.CreateWorkerRun(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimNextWorkerRun(ctx, worker.ID)
	if err != nil || claimed.ID != run.ID {
		t.Fatal("missing direct run", err)
	}
	for i, line := range []string{"old", "previous", "newest 记录记录记录"} {
		if _, err := db.AddWorkerRunProgress(ctx, run.ID, worker.ID, claimed.ClaimID, []string{"one", "two", "three"}[i], line); err != nil {
			t.Fatal(err)
		}
	}
	lines, review, err := db.RecentWorkerHistory(ctx, claimed, 2, 8)
	if err != nil || review != "" || !slices.Equal(lines, []string{"newest 记录", "previous"}) {
		t.Fatalf("lines=%v review=%q err=%v", lines, review, err)
	}
}
