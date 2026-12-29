package store

import (
	"errors"
	"testing"
)

func TestTaskActivityChecksEachPageAndSeparatesFiles(t *testing.T) {
	db, ctx := openTestStore(t), t.Context()
	sender, owner, reviewer := mkUser(t, db, "sender", false), mkUser(t, db, "owner", false), mkUser(t, db, "reviewer", false)
	task := mkTask(t, db, mkProject(t, db, sender.ID).ID, sender.ID, owner.ID, "task", nil)
	if _, err := db.ReplaceTaskParticipants(ctx, task.ID, sender.ID, []TaskParticipantInput{{UserID: reviewer.ID, Role: TaskParticipantReviewer}}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO task_progress(task_id,author_id,content)
		SELECT $1,$2,i::text FROM generate_series(1,22) i`, task.ID, owner.ID)
	mustExec(t, db, `WITH docs AS (
		INSERT INTO files(created_by,original_name,sha256,storage_path)
		SELECT $1,'file-'||i, i::text, i::text FROM generate_series(1,21) i RETURNING id)
		INSERT INTO task_attachments(task_id,kind,file_id,file_ref)
		SELECT $2,'file',id,id::text FROM docs`, owner.ID, task.ID)
	if err := db.ReplaceChecklist(ctx, task.ID, []string{"prepare", "ship"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ToggleChecklist(ctx, task.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	page, err := db.TaskActivityForUser(ctx, task.ID, reviewer.ID, 0, 0)
	if err != nil || len(page.Progress) != 20 || page.Progress[0].Content != "22" || page.NextBefore == 0 ||
		len(page.Files) != 20 || page.Files[0].Output || page.NextFileBefore == 0 ||
		len(page.Checklist) != 2 || !page.Checklist[0].Done || page.Checklist[1].Done {
		t.Fatal(page, err)
	}
	if err := db.AddProgress(ctx, task.ID, owner.ID, "newer"); err != nil {
		t.Fatal(err)
	}
	notes, err := db.TaskActivityForUser(ctx, task.ID, reviewer.ID, page.NextBefore, 0)
	if err != nil || len(notes.Progress) != 2 || notes.Progress[0].Content != "2" || notes.NextBefore != 0 || len(notes.Files)+len(notes.Checklist) != 0 {
		t.Fatal(notes, err)
	}
	files, err := db.TaskActivityForUser(ctx, task.ID, reviewer.ID, 0, page.NextFileBefore)
	if err != nil || len(files.Files) != 1 || files.Files[0].ID >= page.NextFileBefore || files.NextFileBefore != 0 || len(files.Progress)+len(files.Checklist) != 0 {
		t.Fatal(files, err)
	}
	if _, err := db.ReplaceTaskParticipants(ctx, task.ID, sender.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TaskActivityForUser(ctx, task.ID, reviewer.ID, page.NextBefore, 0); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := db.TaskActivityForUser(ctx, task.ID, reviewer.ID, 0, page.NextFileBefore); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
