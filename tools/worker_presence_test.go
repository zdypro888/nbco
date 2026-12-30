package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerhub"
	"github.com/zdypro888/nbco/workerproto"
)

type presenceConn struct{}

func (presenceConn) Send(workerhub.Msg) error { return nil }

func TestDispatchPrefersCompatibleActiveClients(t *testing.T) {
	now := time.Now()
	old := now.Add(-time.Hour)
	recent := now.Add(-65 * time.Second)
	candidates := []*store.User{
		{ID: 1, Name: "never"},
		{ID: 2, Name: "offline", WorkerLastSeen: &old},
		{ID: 3, Name: "legacy", WorkerLastSeen: &now},
		{ID: 4, Name: "polling", WorkerLastSeen: &recent},
	}
	pool := dispatchPool{workers: candidates, needsResponses: true, reserved: map[int64]int64{}, caps: map[int64]*store.WorkerCapability{
		3: {Engine: "codex", Capabilities: []string{"code"}},
		4: {Engine: "builtin", Capabilities: []string{workerproto.ResponsesCapability}},
	}}
	d := Deps{Workers: workerhub.New()}
	d.Workers.Attach(3, presenceConn{})
	plan := workerDispatchPlan{Scores: map[int64]int{1: 5, 2: 5, 3: 5}}
	if got := pool.pick(d, plan); got.w.ID != 4 || !strings.Contains(got.note(), "最近活跃") {
		t.Fatal("a healthy HTTP worker should receive work despite lower fit")
	}
	pool.needsResponses = false
	if got := pool.pick(d, plan); got.w.ID != 3 || !strings.Contains(got.note(), "当前在线") {
		t.Fatal("legacy Chat clients must stay eligible")
	}
	pool.workers = candidates[:2]
	if got := pool.pick(d, plan); got.w.ID != 2 || !strings.Contains(got.note(), "离线") {
		t.Fatal("prefer a returning worker to an unbound one")
	}
	pool.workers = candidates[2:3]
	pool.needsResponses = true
	if got := pool.pick(d, plan); !strings.Contains(got.note(), "更新工作机") {
		t.Fatal("queueing for an old client must give an upgrade hint")
	}
}

func TestMaterialDispatchPreservesOwnershipAndExplicitChoice(t *testing.T) {
	ctx := t.Context()
	f := newPlanningFixture(t, true)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	other := mkToolsUser(t, f.s, "someone", false)
	outsider, _, err := f.s.CreateWorker(ctx, "other", other.ID)
	must(err)
	must(f.s.WorkerHeartbeat(ctx, outsider.ID))
	must(f.s.SetWorkerAdmin(ctx, f.boss.ID, f.a.ID, true))
	must(f.s.WorkerHeartbeat(ctx, f.b.ID))
	d := Deps{Store: f.s, Workers: workerhub.New(), WorkerRequiresResponses: func(context.Context) bool { return true }}
	d.Workers.Attach(outsider.ID, presenceConn{})
	job := dispatchJob{Kind: store.TaskKindMaterials}
	got, err := pickOwnedWorker(ctx, d, f.boss, 0, job, nil)
	must(err)
	if got.ID != f.b.ID {
		t.Fatal("neither an offline admin nor another owner's worker should take precedence")
	}
	d.Workers.Attach(f.a.ID, presenceConn{})
	_, err = f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: f.a.ID, Engine: "codex", Capabilities: []string{"code"}})
	must(err)
	_, err = f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: f.b.ID, Engine: "builtin", Capabilities: []string{workerproto.ResponsesCapability}})
	must(err)
	got, err = pickOwnedWorker(ctx, d, f.boss, 0, job, nil)
	must(err)
	if got.ID != f.b.ID {
		t.Fatal("an old client cannot automatically take a Responses job over a compatible worker")
	}
	got, err = pickOwnedWorker(ctx, d, f.boss, f.a.ID, job, nil)
	must(err)
	if got.ID != f.a.ID {
		t.Fatal("must preserve explicit assignments")
	}
	if _, err = pickOwnedWorker(ctx, d, other, f.a.ID, job, nil); err == nil {
		t.Fatal("member assigned a worker they do not own")
	}
}

func TestListWorkersReportsBindingAndPresenceSeparately(t *testing.T) {
	ctx := t.Context()
	f := newPlanningFixture(t, true)
	code, err := f.s.NewWorkerBindCode(ctx, f.a.ID, f.boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := f.s.RedeemWorkerBindCode(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	hub := workerhub.New()
	d := Deps{Store: f.s, TZ: time.UTC, Workers: hub}
	tools := ForUser(d, f.boss, nil)
	list := func() string { return callToolByName(t, tools, "list_workers", map[string]any{}) }
	got := list()
	if !strings.Contains(got, "A（待连接") || !strings.Contains(got, "B（待绑定") || strings.Contains(got, token) || strings.Contains(got, code) {
		t.Fatal("chat should distinguish first contact without giving out binding secrets")
	}
	if _, err = f.s.Pool().Exec(ctx, `UPDATE users SET worker_last_seen=now()-interval '1 hour' WHERE id=$1`, f.a.ID); err != nil {
		t.Fatal(err)
	}
	if got = list(); !strings.Contains(got, "A（离线") || !strings.Contains(got, "原客户端") {
		t.Fatal("offline worker should be directed to its existing client")
	}
	if err = f.s.WorkerHeartbeat(ctx, f.a.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list(), "A（最近活跃") {
		t.Fatal("recent poll lost")
	}
	hub.Attach(f.a.ID, presenceConn{})
	if !strings.Contains(list(), "A（🔗 在线") {
		t.Fatal("realtime presence lost")
	}
	if _, err = f.s.RevokeWorker(ctx, f.a.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list(), "A（已停用") {
		t.Fatal("disabled worker looked connected")
	}
}
