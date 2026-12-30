package store

import (
	"strings"
	"testing"
)

func TestWorkerSessionRemapInvalidatesOnlyNativeState(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	boss := mkUser(t, s, "owner", true)
	w, _, err := s.CreateWorker(ctx, "worker", boss.ID)
	must(err)
	task := mkTask(t, s, mkProject(t, s, boss.ID).ID, boss.ID, w.ID, "review files", nil)
	run, err := s.ClaimNextWorkerRun(ctx, w.ID)
	must(err)
	ws, err := s.ClaimWorkerSession(ctx, w.ID, "codex", "repo", "test", "test", run.ID, &task.ID)
	must(err)
	fp, changed := strings.Repeat("1", 64), strings.Repeat("2", 64)
	check := func(ref, fingerprint, dir string) {
		t.Helper()
		current, err := scanWorkerSession(s.pool.QueryRow(ctx, `SELECT `+workerSessionCols+` FROM worker_sessions WHERE id=$1`, ws.ID))
		must(err)
		if current.EngineSessionRef != ref || current.EngineRuntimeFingerprint != fingerprint || current.Workdir != dir || current.Summary != "scope summary" {
			t.Fatalf("unexpected native state %+v", current)
		}
	}
	must(s.UpdateWorkerSession(ctx, ws.ID, w.ID, run.ID, &task.ID, "scope summary", "initial", fp, "/a"))
	must(s.UpdateWorkerSessionForClaim(ctx, ws.ID, w.ID, run.ID, run.ClaimID, "", "", "", "/a"))
	check("initial", fp, "/a")
	must(s.UpdateWorkerSessionForClaim(ctx, ws.ID, w.ID, run.ID, run.ClaimID, "", "initial", fp, "/b"))
	check("", "", "/b")
	must(s.UpdateWorkerSessionForClaim(ctx, ws.ID, w.ID, run.ID, run.ClaimID, "", "next", fp, "/b"))
	check("next", fp, "/b")
	must(s.UpdateWorkerSession(ctx, ws.ID, w.ID, run.ID, &task.ID, "", "", changed, "/b"))
	check("", "", "/b")
	must(s.UpdateWorkerSessionForClaim(ctx, ws.ID, w.ID, run.ID, run.ClaimID, "", "replacement", changed, "/c"))
	check("replacement", changed, "/c")
	final := testWorkerFinalization(run.ClaimID, "failed")
	_, _, _, err = s.FailWorkerRun(ctx, run.ID, w.ID, run.ClaimID, "retry", final)
	must(err)
	for range 2 {
		must(s.UpdateWorkerSessionForFinalization(ctx, ws.ID, w.ID, run.ID, run.ClaimID, final.ID, "", "", changed, "/d"))
		check("", "", "/d")
	}
}
