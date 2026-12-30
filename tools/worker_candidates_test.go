package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerhub"
)

func TestWorkerCandidateInspectionRespectsLiveGrantsAndDoesNotAssign(t *testing.T) {
	ctx := t.Context()
	f := newPlanningFixture(t, false)
	admin := mkToolsUser(t, f.s, "admin", true)
	d := Deps{Store: f.s, TZ: time.UTC, Workers: workerhub.New(),
		WorkerRequiresResponses: func(context.Context) bool { return true },
		SubcallAI: func(context.Context, *store.User, SubcallRequest) (string, error) {
			t.Fatal("read-only candidate inspection called another model")
			return "", nil
		}}
	const name = "list_worker_candidates"
	if namesOf(ForUser(d, f.boss, nil))[name] {
		t.Fatal("visible without delegation rights")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	target := fmt.Sprint(f.b.ID)
	must(f.s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: f.boss.ID, Action: perm.ActCreateProject, Target: target, GrantedBy: admin.ID}))
	must(f.s.WorkerHeartbeat(ctx, f.b.ID))
	d.Workers.Attach(f.b.ID, presenceConn{})
	_, err := f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: f.b.ID,
		OS: "linux", Arch: "arm64", Engine: "builtin", Hostname: "private-host", Workdir: "private-path", CLIName: "private-cli",
		Metadata: json.RawMessage(`{"note":"private-note","installed_engines":["private-path","dsh","dsh"]}`), Capabilities: []string{"tool:pandoc"}})
	must(err)
	task, err := f.s.CreateTask(ctx, &store.Task{ProjectID: f.input["project_id"].(int64), AssignerID: f.boss.ID, AssigneeID: f.b.ID, Title: "private-task", Kind: "operations"})
	must(err)
	must(f.s.RecordTaskOutcome(ctx, store.TaskOutcomeInput{TaskID: task.ID, AssigneeID: f.b.ID, ReviewerID: f.boss.ID, TaskKind: task.Kind, Outcome: store.TaskOutcomeRejected}))
	ts := ForUser(d, f.boss, nil)
	if namesOf(StripGroupSensitive(ForUser(d, f.boss, nil)))[name] {
		t.Fatal("review history exposed to a shared group")
	}
	for i := 0; i < 2; i++ {
		raw := callToolByName(t, ts, name, map[string]any{})
		var page workerOptions
		must(json.Unmarshal([]byte(raw), &page))
		if len(page.Workers) != 1 || strings.Contains(raw, "private-") || !strings.Contains(raw, "tool:pandoc") {
			t.Fatalf("candidate data: %s", raw)
		}
		w := page.Workers[0]
		if w.Engine != "builtin" || strings.Join(w.Installed, ",") != "dsh" {
			t.Fatalf("confused installed and active engines: %v", w)
		}
		if w.WorkerID != f.b.ID || w.Open != 1 || !w.Owned || !w.Online || !w.Recent || !w.Upgrade || w.Reported == nil || w.Arch != "arm64" || w.Reviews["operations"].Rejected != 1 {
			t.Fatalf("facts: %+v", w)
		}
	}
	must(f.s.RevokePerm(ctx, admin.ID, store.KindActive, f.boss.ID, perm.ActCreateProject, target))
	for _, tool := range ts {
		if tool.Name == name {
			if raw, err := tool.Handler(ctx, json.RawMessage(`{}`)); !errors.Is(err, store.ErrForbidden) || raw != "" {
				t.Fatalf("stale authorization: %s %v", raw, err)
			}
		}
	}
	if raw := callToolByName(t, workerTools(d, f.boss), name, map[string]any{}); raw != `{"workers":[]}` {
		t.Fatalf("stale grant released records: %s", raw)
	}
}

func TestWorkerCandidatePagingKeepsWholeRows(t *testing.T) {
	f := newPlanningFixture(t, true)
	d := Deps{Store: f.s, TZ: time.UTC}
	var labels []string
	for i := 0; i < 50; i++ {
		labels = append(labels, fmt.Sprintf("tool:%d-%s", i, strings.Repeat("x", 100)))
	}
	for i := 0; i < 9; i++ {
		w, _, err := f.s.CreateWorker(t.Context(), fmt.Sprintf("worker%d", i), f.boss.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.s.UpsertWorkerCapability(t.Context(), store.WorkerCapabilityInput{WorkerID: w.ID, Capabilities: labels}); err != nil {
			t.Fatal(err)
		}
	}
	ts := ForUser(d, f.boss, nil)
	var last int64
	seen, pages := 0, 0
	for {
		raw := callToolByName(t, ts, "list_worker_candidates", map[string]any{"after_id": last})
		var page workerOptions
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(raw) > toolOutputLimit || len(page.Workers) == 0 {
			t.Fatalf("bad page, size=%d: %v", len(raw), err)
		}
		pages++
		for _, w := range page.Workers {
			if w.WorkerID <= last || w.WorkerID > f.b.ID && !w.Truncated {
				t.Fatal("invalid ordering or truncation", w)
			}
			last = w.WorkerID
			seen++
		}
		if page.AfterID == 0 {
			break
		}
		if page.AfterID != last {
			t.Fatal("cursor did not match final row")
		}
	}
	if pages < 2 || seen != 11 {
		t.Fatal(pages, seen)
	}
}
