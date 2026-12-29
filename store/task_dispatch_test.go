package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zdypro888/ihtml/progress"
	"github.com/zdypro888/nbco/workerproto"
)

func TestDispatchActionsRequireCurrentLinkedAgent(t *testing.T) {
	tsk := &Task{ID: 8, Revision: 2, AssignerID: 3, AssigneeID: 7, Status: TaskPending}
	u := &User{ID: 3, Status: UserActive}
	r := WorkerRun{ID: 9, TaskID: &tsk.ID, TaskRevision: &tsk.Revision, WorkerID: 7, Executor: workerproto.ExecutorAgent, Status: WorkerRunQueued}
	if !slices.Equal(r.Dispatch(tsk, u, time.Now()).Actions(), []string{progress.Pause}) {
		t.Fatal("owner lost pause")
	}
	for _, change := range []func(*WorkerRun){
		func(r *WorkerRun) { r.TaskID = nil }, func(r *WorkerRun) { rev := int64(1); r.TaskRevision = &rev },
		func(r *WorkerRun) { r.WorkerID++ }, func(r *WorkerRun) { r.Executor = workerproto.ExecutorCommand },
		func(r *WorkerRun) { r.ClaimID = "live" }, func(r *WorkerRun) { r.Status = WorkerRunClaimed },
		func(r *WorkerRun) { r.Status = WorkerRunCompleted }, func(r *WorkerRun) { r.Status = WorkerRunAwaitingInput },
		func(r *WorkerRun) { r.Failures = workerMaxFailures },
	} {
		current := r
		change(&current)
		if a := current.Dispatch(tsk, u, time.Now()).Actions(); len(a) > 0 {
			t.Fatalf("unsafe controls %v", a)
		}
	}
	for _, actor := range []*User{nil, {ID: 3, Status: UserDisabled}, {ID: 3, Status: UserActive, IsWorker: true}, {ID: 4, Status: UserActive}} {
		if len(r.Dispatch(tsk, actor, time.Now()).Actions()) != 0 {
			t.Fatal("actor allowed to control another owner's work")
		}
	}
}

func TestTaskDispatchCASAndReplacement(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	owner := mkUser(t, f.s, "派单人", false)
	task := mkTask(t, f.s, f.p.ID, owner.ID, f.worker.ID, "核对月报", nil)
	get := func() *WorkerRun {
		r, err := f.s.LatestWorkerRunForTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := get()
	d := first.Dispatch(task, owner, time.Now())
	pause := progress.Control{ID: d.ID, Version: d.Version, Action: progress.Pause}
	if err := f.s.ControlTaskDispatch(ctx, mkUser(t, f.s, "旁观者", false).ID, pause); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unrelated actor: %v", err)
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- f.s.ControlTaskDispatch(ctx, owner.ID, pause) }()
	}
	passed, conflicts := 0, 0
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			passed++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if passed != 1 || conflicts != 1 {
		t.Fatalf("applied %d conflicts %d", passed, conflicts)
	}
	entries, err := f.s.ProgressOf(ctx, task.ID)
	if err != nil || len(entries) != 1 || entries[0].AuthorID != owner.ID {
		t.Fatalf("progress: %+v, %v", entries, err)
	}
	if _, err := f.s.ClaimNextWorkerRun(ctx, f.worker.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claim while paused: %v", err)
	}
	a, err := f.s.WorkerActivities(ctx, []int64{f.worker.ID})
	if err != nil || a[f.worker.ID].Paused != 1 || a[f.worker.ID].Queued != 0 {
		t.Fatalf("counts: %+v %v", a, err)
	}
	held := get()
	if !held.Paused() || held.Attempts != 0 || held.ID != first.ID {
		t.Fatal("changed execution identity")
	}
	heldVersion := held.Dispatch(task, owner, time.Now()).Version
	goal := "改为核对两期"
	task, err = f.s.UpdateTaskContent(ctx, task.ID, &goal, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	current := get()
	if !current.Paused() || current.ID == held.ID {
		t.Fatal("replacement did not preserve hold")
	}
	resume := progress.Control{ID: d.ID, Version: heldVersion, Action: progress.Resume}
	if err := f.s.ControlTaskDispatch(ctx, owner.ID, resume); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale control %v", err)
	}
	resume.Version = current.Dispatch(task, f.boss, time.Now()).Version
	if err := f.s.ControlTaskDispatch(ctx, f.boss.ID, resume); err != nil {
		t.Fatal(err)
	}
	ready := get()
	pause.Version = ready.Dispatch(task, owner, time.Now()).Version
	claim := f.claim()
	if claim.ID != current.ID || claim.Paused() || claim.Attempts != 1 {
		t.Fatal("did not resume in place")
	}
	if err := f.s.ControlTaskDispatch(ctx, owner.ID, pause); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim changed by stale control %v", err)
	}
	if got := get(); got.ClaimID != claim.ClaimID || got.Status != WorkerRunClaimed {
		t.Fatal("live lease lost")
	}
}

func TestTaskDispatchRetryPreservesBackoffAndAttempts(t *testing.T) {
	f := newPracticeFixture(t)
	ctx := t.Context()
	task, r := f.start("检查文件")
	failed, _, _, err := f.s.FailWorkerRun(ctx, r.ID, f.worker.ID, r.ClaimID, "临时错误", testWorkerFinalization(r.ClaimID, "fail"))
	if err != nil || failed.Status != WorkerRunRetryWait {
		t.Fatalf("fail: %v", err)
	}
	control := func(action string) progress.Control {
		run, err := f.s.WorkerRunByID(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		d := run.Dispatch(task, f.boss, time.Now())
		if !slices.Contains(d.Actions(), action) {
			t.Fatalf("missing %s in %v", action, d.Actions())
		}
		c := progress.Control{ID: d.ID, Version: d.Version, Action: action}
		if err := f.s.ControlTaskDispatch(ctx, f.boss.ID, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	control(progress.Pause)
	paused, err := f.s.WorkerRunByID(ctx, r.ID)
	if err != nil || !slices.Equal(paused.Dispatch(task, f.boss, time.Now()).Actions(), []string{progress.Resume}) {
		t.Fatalf("pause retry: %v", err)
	}
	control(progress.Resume)
	waiting, err := f.s.WorkerRunByID(ctx, r.ID)
	if err != nil || !waiting.AvailableAt.Equal(failed.AvailableAt) || waiting.Failures != 1 {
		t.Fatal("resume reset backoff")
	}
	if _, err = f.s.ClaimNextWorkerRun(ctx, f.worker.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("early claim: %v", err)
	}
	c := control(progress.Retry)
	if err = f.s.ControlTaskDispatch(ctx, f.boss.ID, c); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry applied twice: %v", err)
	}
	next := f.claim()
	if next.ID != r.ID || next.Attempts != 2 || next.Failures != 1 || next.ClaimID == r.ClaimID {
		t.Fatal("unexpected retry lease")
	}
	if _, err = f.s.ClaimNextWorkerRun(ctx, f.worker.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("duplicate: %v", err)
	}
}
