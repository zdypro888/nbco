package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestCanceledReadOnlySkipsClientCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, "GET", "/api/users", nil)
	err := fmt.Errorf("read: %w", context.Canceled)
	if canceledRead(req, err) {
		t.Fatal("internal cancellation suppressed")
	}
	cancel()
	if !canceledRead(req, err) || canceledRead(req, context.DeadlineExceeded) || canceledRead(req, store.ErrNotFound) {
		t.Fatal("cancellation classification")
	}
}

func TestWorkResultsDirectory(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin := newTeamClient(t, db, boss)
	user := newTeamClient(t, db, member)
	ctx := t.Context()
	proj, err := db.CreateProject(ctx, "internal", "", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.CreateTask(ctx, &store.Task{ProjectID: proj.ID, AssignerID: boss.ID, AssigneeID: member.ID, Title: "directory-private-task"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(c teamClient, query string) []store.WorkResult {
		t.Helper()
		raw := c.request("GET", "/api/users?work_days=30&"+query, "", "", 200)
		var p struct {
			Work []store.WorkResult `json:"work_results"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil || strings.Contains(raw, "directory-private-task") {
			t.Fatal("invalid response or private task leaked", err)
		}
		return p.Work
	}
	if rows := read(user, ""); len(rows) != 1 || rows[0].UserID != member.ID || rows[0].Open != 1 {
		t.Fatal(rows)
	}
	if rows := read(user, "q=boss"); len(rows) != 0 {
		t.Fatal("users outside visible page or scope", rows)
	}
	if rows := read(admin, ""); len(rows) != 2 || rows[1].Open != 1 {
		t.Fatal(rows)
	}
	if rows := read(admin, "q=boss"); len(rows) != 1 || rows[0].UserID != boss.ID {
		t.Fatal(rows)
	}
	if raw := user.request("GET", "/api/users", "", "", 200); strings.Contains(raw, "work_results") {
		t.Fatal("changed unrequested payload")
	}
	for _, bad := range []string{"-3", "0", "91", "bad"} {
		user.request("GET", "/api/users?work_days="+bad, "", "", 400)
	}
}

func TestExternalApprovalNamesPlugin(t *testing.T) {
	reason, view := ihtmlApprovalDetails("office__submit", json.RawMessage(`{"target":"a"}`))
	if view == nil || view.ConfirmText != "确认调用" || len(view.Facts) != 1 || view.Facts[0].Value != "office__submit" || !strings.Contains(reason, "外部服务") || !strings.Contains(ihtmlToolTitle("office__submit"), "office__submit") {
		t.Fatal(reason, view)
	}
}
