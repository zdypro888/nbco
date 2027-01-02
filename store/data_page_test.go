package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/workerproto"
)

func TestCatalogPageMetadata(t *testing.T) {
	s := openTestStore(t)
	for _, super := range []bool{false, true} {
		user := mkUser(t, s, map[bool]string{false: "member", true: "admin"}[super], super)
		for _, src := range DataSources(super) {
			desc, ok := VisibleDataSource(src.Name, super)
			if !ok || desc.Visibility == "" || desc.Visibility != src.Visibility {
				t.Fatalf("invalid visibility: %v", src)
			}
			for key, values := range src.FilterValues {
				if len(values) == 0 || !slices.Contains(src.Fields, key) {
					t.Fatalf("%s.%s is not declared", src.Name, key)
				}
				for _, value := range values {
					if err := src.ValidateFilter(key, value); err != nil {
						t.Fatal(err)
					}
				}
			}
			p, err := s.ReadDataPage(t.Context(), user.ID, super, DataReadQuery{Source: src.Name, Limit: 1})
			if err != nil {
				t.Fatalf("%s: %v", src.Name, err)
			}
			if p.Total < len(p.Rows) || p.Count != len(p.Rows) || p.HasMore != (p.Count < p.Total) || p.Visibility != desc.Visibility || p.Rows == nil {
				t.Fatalf("%s: inconsistent page %+v", src.Name, p)
			}
		}
	}
}

func TestExactQueuesDoNotSubstituteForEachOther(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	admin := mkUser(t, s, "admin", true)
	owner := mkUser(t, s, "owner", false)
	other := mkUser(t, s, "other", false)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(u *User, source string, filters map[string]string, total int) *DataPage {
		t.Helper()
		page, err := s.ReadDataPage(ctx, u.ID, u.IsSuperadmin, DataReadQuery{Source: source, Filters: filters})
		check(err)
		if page.Total != total {
			t.Fatalf("%s: %+v want %d, got %+v", source, filters, total, page)
		}
		data, _ := json.Marshal(page)
		if strings.Contains(string(data), "must-not-appear") {
			t.Fatalf("private metadata in %s", data)
		}
		return page
	}
	worker, _, err := s.CreateWorker(ctx, "worker", owner.ID)
	check(err)
	run, err := s.CreateWorkerRun(ctx, WorkerRunSpec{WorkerID: worker.ID, RequestedBy: owner.ID, Title: "direct", Executor: workerproto.ExecutorCommand, ScopeType: "ops", ScopeKey: "local", Input: json.RawMessage(`{"command":"must-not-appear"}`)})
	check(err)
	active := map[string]string{"active": "true"}
	read(owner, "worker_runs", active, 1)
	read(other, "worker_runs", active, 0)
	read(admin, "worker_runs", active, 1)
	read(admin, "tasks", nil, 0)
	_, err = s.CancelWorkerRun(ctx, run.ID, owner.ID, false, "stop")
	check(err)
	read(admin, "worker_runs", active, 0)
	read(owner, "worker_runs", map[string]string{"status": WorkerRunCancelled}, 1)
	if _, err = s.ListWorkerRuns(ctx, owner.ID, false, "invalid", 10); !errors.Is(err, ErrInvalidDataQuery) {
		t.Fatalf("bad scope: %v", err)
	}
	project := mkProject(t, s, owner.ID)
	task, err := s.CreateTask(ctx, &Task{ProjectID: project.ID, AssignerID: owner.ID, AssigneeID: other.ID, Title: "review"})
	check(err)
	_, err = s.UpsertDecisionItem(ctx, DecisionItem{OwnerID: owner.ID, Kind: "review", Title: "review", RefType: "task", RefID: &task.ID})
	check(err)
	for _, status := range []string{TaskPending, TaskDone, TaskCancelled} {
		_, err = s.Pool().Exec(ctx, `UPDATE tasks SET status=$1 WHERE id=$2`, status, task.ID)
		check(err)
		items, err := s.ListDecisionItems(ctx, owner.ID, "open", 30)
		check(err)
		if (len(items) == 1) != (status == TaskDone) {
			t.Fatalf("unexpected decision for %s", status)
		}
		for _, user := range []*User{owner, admin} {
			read(user, "decisions", map[string]string{"status": "open"}, len(items))
		}
		read(other, "decisions", map[string]string{"status": "open"}, 0)
	}
	_, err = s.CreatePendingApproval(ctx, owner.ID, "example", "must-not-appear", 9, 10)
	check(err)
	read(admin, "pending_approvals", nil, 1)
	if _, err = s.ReadDataPage(ctx, owner.ID, false, DataReadQuery{Source: "pending_approvals"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unavailable source %v", err)
	}
	_, err = s.Pool().Exec(ctx, `UPDATE pending_approvals SET expires_at=now()-interval '1 second'`)
	check(err)
	read(admin, "pending_approvals", nil, 0)
	_, err = s.CreateFile(ctx, &File{Source: FileSourceReceipt, CreatedBy: &owner.ID, OriginalName: "receipt"})
	check(err)
	read(owner, "files", map[string]string{"content_index_status": "pending"}, 0)
	read(owner, "files", map[string]string{"vector_index_status": "not_indexed"}, 1)
	read(owner, "material_cases", active, 0)
}

func TestUnsavedIntakesAreScopedBeforeLimiting(t *testing.T) {
	s := openTestStore(t)
	user := mkUser(t, s, "user", false)
	other := mkUser(t, s, "other", false)
	ctx := t.Context()
	_, err := s.Pool().Exec(ctx, `INSERT INTO file_intakes (user_id,source,original_name,status) VALUES
 ($1,'telegram','old-private','failed'),($1,'telegram:group:100','old-group','pending'),
 ($1,'telegram:group:111','other-group','failed'),($2,'telegram','other-private','failed'),
 ($1,'telegram','newer','saved'),($1,'telegram:group:100','newer','saved')`, user.ID, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	for channel, name := range map[string]string{"private": "old-private", "telegram:group:100": "old-group", "": "other-group"} {
		items, err := s.RecentUnsavedIntakes(ctx, user.ID, channel, 1, time.Now().Add(-time.Hour))
		if err != nil || len(items) != 1 || items[0].OriginalName != name {
			t.Fatalf("%q: %+v %v", channel, items, err)
		}
	}
}

func TestDataPageCursorReflectsDeliveredRows(t *testing.T) {
	p := DataPage{Offset: MaxDataOffset - 1, Limit: 2, Total: MaxDataOffset + 2, Rows: make([]json.RawMessage, 2)}
	p.Trim(2)
	if !p.HasMore || !p.PageFull || !p.RefineRequired {
		t.Fatalf("cannot offer another offset: %+v", p)
	}
	p.Trim(1)
	if !p.HasMore || p.PageFull || p.RefineRequired || p.NextOffset != MaxDataOffset {
		t.Fatalf("last offset still allowed: %+v", p)
	}
}

func TestMultipleIdentitiesHaveStablePageOrdering(t *testing.T) {
	s := openTestStore(t)
	u := mkUser(t, s, "member", false)
	_, err := s.Pool().Exec(t.Context(), `INSERT INTO identities(provider, external_id, user_id)
	SELECT 'alias',id::text,$1 FROM generate_series(1,13) id`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for off := 0; off < 13; off += 2 {
		page, err := s.ReadDataPage(t.Context(), u.ID, false, DataReadQuery{Source: "identities", Filters: map[string]string{"provider": "alias"}, Limit: 2, Offset: off})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 13 || page.HasMore != (off < 12) {
			t.Fatalf("incorrect page metadata at %d", off)
		}
		for _, row := range page.Rows {
			if seen[string(row)] {
				t.Fatalf("same identity on multiple pages at %d", off)
			}
			seen[string(row)] = true
		}
	}
	if len(seen) != 13 {
		t.Fatalf("got %d identities", len(seen))
	}
}

func TestExactTaskFiltersFollowLiveRoles(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss := mkUser(t, s, "boss", true)
	owner := mkUser(t, s, "owner", false)
	assignee := mkUser(t, s, "assignee", false)
	reviewer := mkUser(t, s, "reviewer", false)
	project := mkProject(t, s, owner.ID)
	task, err := s.CreateTask(ctx, &Task{ProjectID: project.ID, AssignerID: owner.ID, AssigneeID: assignee.ID, Title: "handoff"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ReplaceTaskParticipants(ctx, task.ID, owner.ID, []TaskParticipantInput{{UserID: reviewer.ID, Role: TaskParticipantReviewer}})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{TaskPending, TaskAwaitingInput, TaskDone, TaskAccepted} {
		if _, err = s.Pool().Exec(ctx, `UPDATE tasks SET status=$1 WHERE id=$2`, status, task.ID); err != nil {
			t.Fatal(err)
		}
		for _, u := range []*User{boss, owner, assignee, reviewer} {
			review, err := s.TasksAwaitingReview(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			work, err := s.TasksOfAssignee(ctx, u.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]int{"awaiting_my_review": len(review), "my_open_work": len(work)} {
				p, err := s.ReadDataPage(ctx, u.ID, u.IsSuperadmin, DataReadQuery{Source: "tasks", Filters: map[string]string{key: "true"}})
				if err != nil || p.Total != want {
					t.Fatalf("%s %s %s want %d, got %+v %v", status, u.Name, key, want, p, err)
				}
			}
			if u == reviewer && status == TaskDone && len(review) != 1 {
				t.Fatal("delegated reviewer missing")
			}
		}
	}
}
