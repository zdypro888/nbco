package store

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestTaskBoardScopesCountsAndFilters(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss, alice := mkUser(t, s, "manager", true), mkUser(t, s, "Alice", false)
	bob, other := mkUser(t, s, "Bob", false), mkUser(t, s, "Other", false)
	project := mkProject(t, s, boss.ID)
	now := time.Now()
	late, soon := now.Add(-time.Hour), now.Add(time.Hour)
	pre := mkTask(t, s, project.ID, boss.ID, bob.ID, "review", &late)
	_, err := s.ReplaceTaskParticipants(ctx, pre.ID, boss.ID, []TaskParticipantInput{{UserID: alice.ID, Role: TaskParticipantReviewer}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SubmitTask(ctx, pre.ID); err != nil {
		t.Fatal(err)
	}
	blocked, err := s.CreateTask(ctx, &Task{ProjectID: project.ID, AssignerID: boss.ID, AssigneeID: alice.ID,
		Title: "second 100%", Deadline: &late, DependsOn: []int64{pre.ID}})
	if err != nil {
		t.Fatal(err)
	}
	wait := mkTask(t, s, project.ID, alice.ID, bob.ID, "waiting", &soon)
	mustExec(t, s, "UPDATE tasks SET status='awaiting_input' WHERE id=$1", wait.ID)
	collab := mkTask(t, s, project.ID, boss.ID, bob.ID, "collaboration", nil)
	_, err = s.ReplaceTaskParticipants(ctx, collab.ID, boss.ID, []TaskParticipantInput{
		{UserID: alice.ID, Role: TaskParticipantCollaborator}, {UserID: other.ID, Role: TaskParticipantWatcher}})
	if err != nil {
		t.Fatal(err)
	}
	private := mkTask(t, s, project.ID, bob.ID, bob.ID, "unrelated", nil)
	board := func(u *User, filter, role, search string, want ...int64) *TaskBoard {
		t.Helper()
		page, err := s.TaskBoardPage(ctx, u, TaskBoardQuery{Filter: filter, Role: role, Search: search, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, task := range page.Tasks {
			got = append(got, task.ID)
		}
		if !reflect.DeepEqual(got, want) || page.Counts[filter] != len(want) {
			t.Fatalf("%s %s/%s %q: got %v, counts %v, want %v", u.Name, filter, role, search, got, page.Counts, want)
		}
		return page
	}
	all := board(alice, "all", "all", "", blocked.ID, wait.ID, pre.ID, collab.ID)
	want := map[string]int{"all": 4, "review": 1, "submitted": 0, "blocked": 1, "input": 1, "overdue": 1, "soon": 1, "history": 0}
	if !reflect.DeepEqual(all.Counts, want) || all.Remaining[blocked.ID] != 1 || all.AsOf.IsZero() {
		t.Fatal(all)
	}
	board(alice, "all", "mine", "", blocked.ID, collab.ID)
	board(alice, "all", "assigned", "", wait.ID)
	board(alice, "review", "", "", pre.ID)
	board(alice, "overdue", "", "", blocked.ID)
	board(alice, "input", "", "", wait.ID)
	board(alice, "blocked", "", "%", blocked.ID)
	board(alice, "soon", "", "BOB", wait.ID)
	board(alice, "all", "", fmt.Sprintf("#%d", private.ID))
	board(other, "all", "all", "")
	board(other, "all", "watching", "", collab.ID)
	board(other, "all", "all", fmt.Sprintf("#%d", collab.ID), collab.ID)
	board(bob, "submitted", "mine", "", pre.ID)
	board(bob, "review", "all", "")
	board(boss, "all", "", "unrelated", private.ID)
	mkTask(t, s, project.ID, boss.ID, bob.ID, fmt.Sprintf("follow up on #%d", pre.ID), nil)
	board(boss, "all", "", fmt.Sprintf("#%d", pre.ID), pre.ID)
	if _, _, err := s.AcceptTask(ctx, pre.ID); err != nil {
		t.Fatal(err)
	}
	board(alice, "blocked", "", "")
	board(boss, "history", "", "", pre.ID)
	board(alice, "review", "", "")
	board(bob, "history", "mine", "", pre.ID)
	board(alice, "history", "watching", "", pre.ID)
	board(bob, "submitted", "mine", "")
}

func TestTaskBoardPagesBeforeHydratingDetails(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss, person := mkUser(t, s, "manager", true), mkUser(t, s, "person", false)
	project := mkProject(t, s, boss.ID)
	_, err := s.pool.Exec(ctx, `INSERT INTO tasks(project_id,assigner_id,assignee_id,title,status)
		SELECT $1,$2,$3,'job '||n,'in_progress' FROM generate_series(1,220) n`, project.ID, boss.ID, person.ID)
	if err != nil {
		t.Fatal(err)
	}
	late := time.Now().Add(-time.Hour)
	urgent := mkTask(t, s, project.ID, boss.ID, person.ID, "urgent", &late)
	seen := map[int64]bool{}
	for offset := 0; offset < 300; offset += 50 {
		page, err := s.TaskBoardPage(ctx, boss, TaskBoardQuery{Offset: offset, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if page.Counts["all"] != 221 || page.Counts["overdue"] != 1 || len(page.Tasks) > 50 ||
			(offset == 0 && (len(page.Tasks) == 0 || page.Tasks[0].ID != urgent.ID)) {
			t.Fatalf("unexpected page: %+v", page)
		}
		for _, task := range page.Tasks {
			if seen[task.ID] {
				t.Fatalf("repeated task %d", task.ID)
			}
			seen[task.ID] = true
		}
	}
	if len(seen) != 221 {
		t.Fatalf("paged %d tasks", len(seen))
	}
}

func TestTaskBoardRejectsInvalidParameters(t *testing.T) {
	for _, q := range []TaskBoardQuery{{Limit: 101}, {Offset: -1, Limit: 1}, {Filter: "unknown", Limit: 1}, {Role: "unknown", Limit: 1},
		{Limit: 1, Search: "\x00"}, {Limit: 1, Search: "\xff"}} {
		if _, err := new(Store).TaskBoardPage(t.Context(), &User{ID: 1}, q); !errors.Is(err, ErrTaskBoardQuery) {
			t.Fatalf("query %+v: %v", q, err)
		}
	}
}
