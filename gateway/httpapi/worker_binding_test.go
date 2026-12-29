package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestWebWorkerBindingHandoff(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := tools.WithInteractionChannel(t.Context(), ihtmlChatChannel)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	admin, owner := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	grant := store.Grant{UserID: member.ID, Kind: store.KindActive, Action: perm.ActManageWorker, Target: store.TargetAll, GrantedBy: boss.ID}
	must(db.GrantPerm(ctx, grant))
	session, err := db.StartSession(ctx, member.ID, ihtmlChatChannel, "eino")
	must(err)
	catalog := tools.ForUserContext(ctx, tools.Deps{Store: db, TZ: time.UTC}, member, &session.ID)
	approve := func(name, args string) {
		t.Helper()
		for _, tool := range catalog {
			if tool.Name != name {
				continue
			}
			invoke := func(message, invocation string) (context.Context, string) {
				id, err := db.AppendMessage(ctx, session.ID, "user", message)
				must(err)
				turn := tools.WithApprovalTurn(ctx, session.ID, id)
				call := ai.WithToolInvocationKey(turn, name+invocation)
				result, err := tool.Handler(call, json.RawMessage(args))
				must(err)
				return call, result
			}
			_, pending := invoke("准备", "propose")
			if !tools.ToolResultPendingApproval(pending) {
				t.Fatal("worker setup did not pause for approval")
			}
			call, result := invoke("同意", "confirm")
			if strings.Contains(result, store.WorkerBindCodePrefix) || !strings.Contains(result, "查看绑定码") {
				t.Fatal("model must only receive handoff instructions")
			}
			replay, err := tool.Handler(call, json.RawMessage(args))
			must(err)
			if replay != result {
				t.Fatal("approval replay lost the private handoff")
			}
			recovered, ok, err := tool.RecoverResult(call, json.RawMessage(args))
			must(err)
			if !ok || recovered != result {
				t.Fatal("recovery must not deliver the code to the model")
			}
			return
		}
		t.Fatalf("%s missing", name)
	}
	approve("create_worker", `{"name":"验收助手"}`)
	workers, err := db.ListWorkers(ctx, member.ID)
	must(err)
	if len(workers) != 1 {
		t.Fatalf("created %d workers", len(workers))
	}
	id := workers[0].ID
	path := fmt.Sprintf("/api/admin/workers/%d/binding-code", id)
	const list = "/api/admin/workers?downloads=1"
	view := owner.request("GET", list, "", "", 200)
	if !strings.Contains(view, `"bound":false`) || !strings.Contains(view, "binding_expires_at") || strings.Contains(view, store.WorkerBindCodePrefix) {
		t.Fatal("worker list should show only availability")
	}
	if strings.Contains(admin.request("GET", list, "", "", 200), "binding_expires_at") {
		t.Fatal("a different admin saw another user's binding")
	}
	admin.request("POST", path, "", "", 404)
	owner.request("GET", path, "", "", 405)
	read := func() string {
		t.Helper()
		req := httptest.NewRequest("POST", path, nil)
		req.Header.Set("Authorization", "Bearer "+owner.token)
		rw := httptest.NewRecorder()
		owner.h.ServeHTTP(rw, req)
		var result struct {
			Code    string    `json:"code"`
			ID      int64     `json:"worker_id"`
			Expires time.Time `json:"expires_at"`
		}
		if rw.Code != 200 || rw.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rw.Body.Bytes(), &result) != nil || !strings.HasPrefix(result.Code, store.WorkerBindCodePrefix) || result.ID != id || !result.Expires.After(time.Now()) {
			t.Fatalf("invalid private response (status %d)", rw.Code)
		}
		return result.Code
	}
	old := read()
	if old != read() {
		t.Fatal("display must not rotate the binding")
	}
	approve("issue_worker_bind_code", fmt.Sprintf(`{"worker_id":%d}`, id))
	code := read()
	if code == old {
		t.Fatal("reissue did not rotate")
	}
	if _, _, err := db.RedeemWorkerBindCode(ctx, old); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("previous binding still valid")
	}
	must(db.RevokePerm(ctx, boss.ID, grant.Kind, member.ID, grant.Action, grant.Target))
	owner.request("POST", path, "", "", 404)
	if raw := owner.request("GET", list, "", "", 200); strings.Contains(raw, "binding_expires_at") || strings.Contains(raw, `"bound"`) {
		t.Fatal("grant revocation was ignored")
	}
	must(db.GrantPerm(ctx, grant))
	bound, credential, err := db.RedeemWorkerBindCode(ctx, code)
	must(err)
	if bound.ID != id {
		t.Fatal("wrong worker bound")
	}
	owner.request("POST", path, "", "", 404)
	for _, viewer := range []teamClient{admin, owner} {
		raw := viewer.request("GET", list, "", "", 200)
		if !strings.Contains(raw, `"bound":true`) || strings.Contains(raw, credential) || strings.Contains(raw, "binding_expires_at") {
			t.Fatal("bound state should be visible independently of the spent invitation")
		}
		if strings.Contains(viewer.request("GET", "/api/admin/workers", "", "", 200), `"bound"`) {
			t.Fatal("worker picker requested binding metadata")
		}
	}
	_, err = db.NewWorkerBindCodeForRequest(ctx, id, member.ID, store.WebWorkerBindingPrefix+"replacement")
	must(err)
	if raw := owner.request("GET", list, "", "", 200); !strings.Contains(raw, `"bound":true`) || !strings.Contains(raw, "binding_expires_at") {
		t.Fatal("issuing a replacement should leave the original binding active")
	}
	if _, err = db.NewWorkerBindCodeForRequest(ctx, id, member.ID, "non-web-recovery"); err != nil {
		t.Fatal(err)
	}
	owner.request("POST", path, "", "", 404)
}

func TestConcurrentWorkerCodeReplacements(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	worker, _, err := db.CreateWorker(ctx, "worker", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	gate := make(chan struct{})
	errs := make(chan error, n)
	for i := range n {
		go func() {
			<-gate
			_, err := db.NewWorkerBindCodeForRequest(ctx, worker.ID, boss.ID, fmt.Sprintf("%sissue-%d", store.WebWorkerBindingPrefix, i))
			errs <- err
		}()
	}
	close(gate)
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	var total int
	if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM worker_bind_codes WHERE worker_id=$1", worker.ID).Scan(&total); err != nil || total != 1 {
		t.Fatalf("want one binding, got %d: %v", total, err)
	}
	if _, err := db.Pool().Exec(ctx, "UPDATE worker_bind_codes SET expires_at=now() WHERE worker_id=$1", worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.WebWorkerBindCode(ctx, boss.ID, worker.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("expired code remained visible")
	}
}

func TestWorkerBindEventDoesNotClaimPresence(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	worker, code, err := db.CreateWorker(ctx, "助手", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: db, bus: events.New(db, nil, nil, Channel, 1)}
	h := server.Handler()
	// Repeating a redeemed candidate represents a lost HTTP response.
	input := fmt.Sprintf(`{"code":%q,"access_token":%q}`, code, strings.Repeat("ab", 24))
	for range 2 {
		r := httptest.NewRequest("POST", "/api/worker/bind", strings.NewReader(input))
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, r)
		if rw.Code != 200 {
			t.Fatalf("bind returned %d", rw.Code)
		}
	}
	var count int
	var kind, detail string
	if err := db.Pool().QueryRow(ctx, `SELECT count(*),min(kind),min(detail) FROM events
        WHERE decider_id=$1 AND source_key LIKE 'worker-bind:%'`, boss.ID).Scan(&count, &kind, &detail); err != nil {
		t.Fatal(err)
	}
	if count != 1 || kind != "AI员工已绑定" || strings.Contains(detail, "已可领取") || strings.Contains(detail, "已上线") || !strings.Contains(detail, "心跳") {
		t.Fatal("expected one binding event without a claim of liveness")
	}
	u, err := db.UserByID(ctx, worker.ID)
	if err != nil || u.WorkerLastSeen != nil {
		t.Fatalf("binding should not create a heartbeat: %v", err)
	}
}
