package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func openAdminAPIFixture(t *testing.T) (*store.Store, *store.User, *store.User) {
	t.Helper()
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NBCO_TEST_PG_DSN not set")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(ctx, dsn)
	must(err)
	t.Cleanup(db.Close)
	conn, err := db.Pool().Acquire(ctx)
	must(err)
	t.Cleanup(conn.Release)
	_, err = conn.Exec(ctx, "SELECT pg_advisory_lock(7767002)")
	must(err)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock(7767002)") })
	// Receipts are transport records without a user foreign key. Reusing the
	// same fixture IDs must not replay a previous test's completed request.
	_, err = conn.Exec(ctx, "TRUNCATE users,projects,events,external_action_receipts RESTART IDENTITY CASCADE")
	must(err)
	boss, err := db.CreateUser(ctx, "boss", true, store.Identity{Provider: "test", ExternalID: "boss"})
	must(err)
	member, err := db.CreateUser(ctx, "member", false, store.Identity{Provider: "test", ExternalID: "member"})
	must(err)
	return db, boss, member
}

func TestTaskBoardHTTP(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token, err := db.IssueAPIToken(ctx, member.ID)
	must(err)
	project, err := db.CreateProject(ctx, "board", "", boss.ID)
	must(err)
	pre, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: boss.ID, AssignerID: boss.ID, Title: "internal prerequisite"})
	must(err)
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: member.ID, AssignerID: boss.ID, Title: "delivery", DependsOn: []int64{pre.ID}})
	must(err)
	s := &Server{store: db}
	handler := s.Handler()
	get := func(url string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: status %d: %s", url, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	body := get("/api/task-board?filter=blocked&limit=1", 200)
	var data struct {
		Tasks  []taskJSON
		Counts map[string]int
	}
	must(json.Unmarshal([]byte(body), &data))
	if len(data.Tasks) != 1 || data.Counts["all"] != 1 || data.Counts["blocked"] != 1 ||
		data.Tasks[0].ID != task.ID || data.Tasks[0].RemainingDependencies != 1 || data.Tasks[0].DependencyCount != 1 ||
		data.Tasks[0].AssigneeName != "member" || data.Tasks[0].AssignerName != "boss" ||
		strings.Contains(body, "internal prerequisite") || strings.Contains(body, "depends_on") {
		t.Fatal(body)
	}
	for _, query := range []string{"offset=nan", "filter=other", "role=other", "limit=101", "limit=0", "offset=-1"} {
		get("/api/task-board?"+query, 400)
	}
	if body = get("/api/me/tasks", 200); !strings.Contains(body, `"assignee_name":"member"`) {
		t.Fatal(body)
	}
	if body = get("/api/task-board?offset=10", 200); !strings.Contains(body, `"tasks":[]`) {
		t.Fatal(body)
	}

	t.Run("self completion and converging prerequisites emit once", func(t *testing.T) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		next, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: boss.ID, AssignerID: boss.ID, Title: "second prerequisite"})
		must(err)
		_, err = db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: member.ID, AssignerID: boss.ID,
			Title: "joint downstream", DependsOn: []int64{pre.ID, next.ID}})
		must(err)
		hub := &tools.EventHub{}
		hub.Set(events.New(db, nil, nil, Channel, 1))
		deps := tools.Deps{Store: db, Events: hub, TZ: time.UTC}
		finish := func(id int64) {
			t.Helper()
			for _, tool := range tools.ForUser(deps, boss, nil) {
				if tool.Name != "update_my_task_status" {
					continue
				}
				result, err := tool.Handler(ctx, []byte(fmt.Sprintf(`{"task_id":%d,"status":"done"}`, id)))
				if err != nil || !strings.Contains(result, "归档") {
					t.Fatalf("finish: %s %v", result, err)
				}
				return
			}
			t.Fatal("missing update_my_task_status tool")
		}
		check := func(n int) {
			t.Helper()
			var count int
			must(db.Pool().QueryRow(ctx, `SELECT count(*) FROM events WHERE decider_id=$1 AND kind='前置任务完成' AND notification_required`, boss.ID).Scan(&count))
			if count != n {
				t.Fatalf("got %d persisted notifications, want %d", count, n)
			}
		}
		finish(pre.ID)
		check(1)
		finish(next.ID)
		check(2)
		hub.Set(events.New(db, nil, nil, Channel, 1))
		must(tools.FireReadyDependents(ctx, deps, pre.ID))
		must(tools.FireReadyDependents(ctx, deps, next.ID))
		check(2)
	})
	if body = get("/api/task-board?filter=blocked", 200); !strings.Contains(body, `"tasks":[]`) {
		t.Fatalf("still blocked: %s", body)
	}
}
