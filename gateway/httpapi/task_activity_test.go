package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func (c teamClient) upload(name, content, key string) int64 {
	return c.uploadFor(name, content, key, "", 200)
}

func (c teamClient) uploadFor(name, content, key, purpose string, status int) int64 {
	c.t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", name)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err = io.WriteString(file, content); err != nil {
		c.t.Fatal(err)
	}
	if purpose != "" {
		if err = writer.WriteField("purpose", purpose); err != nil {
			c.t.Fatal(err)
		}
	}
	if err = writer.Close(); err != nil {
		c.t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/files", &body)
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != status {
		c.t.Fatalf("upload status %d, want %d", w.Code, status)
	}
	if status != 200 {
		return 0
	}
	var result struct{ File fileJSON }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.File.ID == 0 {
		c.t.Fatalf("upload %s failed (%d) %s", name, w.Code, w.Body.String())
	}
	return result.File.ID
}

func TestWebTaskFromAssignmentToAcceptance(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	third, err := db.CreateUser(ctx, "other", false, store.Identity{Provider: "test", ExternalID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	admin, user, other := newTeamClient(t, db, boss), newTeamClient(t, db, member), newTeamClient(t, db, third)
	// Share the same file store just as they do in a running server.
	hub := &tools.EventHub{}
	hub.Set(events.New(db, nil, nil, Channel, 1))
	admin.h = (&Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC, Events: hub}, fileStorePath: t.TempDir()}).Handler()
	user.h, other.h = admin.h, admin.h
	success := func(r teamResponse) teamResponse {
		t.Helper()
		if r.Status != "succeeded" {
			t.Fatalf("operation failed %+v", r)
		}
		return r
	}
	user.request("GET", "/api/task-options", "", "", 403)
	p := success(admin.tool("create_project", `{"name":"新产品"}`, "pj"))
	var options tools.TaskOptions
	if err := json.Unmarshal([]byte(admin.request("GET", "/api/task-options", "", "", 200)), &options); err != nil ||
		len(options.Projects) != 1 || options.Projects[0].Name != "新产品" || len(options.People) != 3 ||
		int64(p.Data["project_id"].(float64)) != options.Projects[0].ID {
		t.Fatalf("unexpected picker %+v %v", options, err)
	}

	assign := fmt.Sprintf(`{"project_id":%d,"title":"设计","description":"首页","assignee_id":%d,"acceptance":"交付设计图","priority":"high"}`, options.Projects[0].ID, member.ID)
	created := success(admin.tool("assign_task", assign, "assign"))
	id, ver := int64(created.Data["task_id"].(float64)), int64(created.Data["revision"].(float64))
	if created.Data["created"] != true || ver < 1 || id == 0 {
		t.Fatal(created)
	}
	if duplicate := success(admin.tool("assign_task", assign, "merge")); duplicate.Data["created"] != false || duplicate.Data["task_id"] != created.Data["task_id"] {
		t.Fatal(duplicate)
	}
	url := fmt.Sprintf("/api/tasks/%d/activity", id)
	scoped := fmt.Sprintf("/api/task-board?project_id=%d&assignee_id=%d", options.Projects[0].ID, member.ID)
	for _, tc := range []struct {
		client teamClient
		path   string
		count  int
	}{
		{user, scoped, 1}, {admin, scoped, 1}, {other, scoped, 0},
		{user, fmt.Sprintf("/api/task-board?assignee_id=%d", boss.ID), 0},
		{user, fmt.Sprintf("/api/task-board?project_id=%d", options.Projects[0].ID+1), 0},
	} {
		var result struct {
			Counts map[string]int `json:"counts"`
			Tasks  []taskJSON     `json:"tasks"`
		}
		raw := tc.client.request("GET", tc.path, "", "", 200)
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Counts["all"] != tc.count || len(result.Tasks) != tc.count {
			t.Fatalf("board scope %s = %s, %v", tc.path, raw, err)
		}
	}
	user.request("GET", "/api/task-board?project_id=-2", "", "", 400)
	user.request("GET", "/api/task-board?assignee_id=0", "", "", 400)
	other.request("GET", url, "", "", 404)
	user.request("GET", url+"?before=1&file_before=2", "", "", 400)
	user.request("GET", url+"?before=-1", "", "", 400)

	start := fmt.Sprintf(`{"task_id":%d,"expected_revision":%d,"status":"in_progress"}`, id, ver)
	if r := other.tool("update_my_task_status", start, "wrong-user"); r.ErrorType != "forbidden" {
		t.Fatal(r)
	}
	working := success(user.tool("update_my_task_status", start, "start"))
	if r := user.tool("update_my_task_status", start, "stale"); r.ErrorType != "revision_conflict" {
		t.Fatal(r)
	}
	ver = int64(working.Data["revision"].(float64))
	progress := fmt.Sprintf(`{"task_id":%d,"expected_revision":%d,"content":"初稿"}`, id, ver)
	success(user.tool("add_progress", progress, "note"))
	success(user.tool("add_progress", progress, "note"))
	report := user.uploadFor("report.txt", "a real deliverable", "report", "task_delivery", 200)
	if replay := user.uploadFor("report.txt", "a real deliverable", "report", "task_delivery", 200); replay != report {
		t.Fatal("duplicate file")
	}
	user.uploadFor("report.txt", "a real deliverable", "report", "material", 409)
	user.uploadFor("report.txt", "a real deliverable", "another", "unknown", 400)
	if materials, err := db.MaterialCases(ctx, member.ID, false, 10); err != nil || len(materials) != 0 {
		t.Fatalf("delivery opened an unwanted material case %v %v", materials, err)
	}
	foreign := other.upload("private.txt", "unrelated", "private")
	if materials, err := db.MaterialCases(ctx, third.ID, false, 10); err != nil || len(materials) != 1 {
		t.Fatalf("regular upload missing %v %v", materials, err)
	}
	deliver := func(ids string) string {
		return fmt.Sprintf(`{"task_id":%d,"expected_revision":%d,"status":"done","note":"第一版","file_ids":[%s]}`, id, ver, ids)
	}
	for i, second := range []int64{foreign, report, 987654321} {
		bad := user.tool("update_my_task_status", deliver(fmt.Sprintf("%d,%d", report, second)), fmt.Sprintf("bad%d", i))
		if bad.ErrorType != "invalid_files" {
			t.Fatal(bad)
		}
	}
	if arts, err := db.TaskArtifacts(ctx, id); err != nil || len(arts) != 0 {
		t.Fatalf("partial delivery %v %v", arts, err)
	}
	payload := deliver(fmt.Sprint(report))
	final := success(user.tool("update_my_task_status", payload, "deliver"))
	success(user.tool("update_my_task_status", payload, "deliver"))
	if final.Data["status"] != store.TaskDone {
		t.Fatal(final)
	}
	ver = int64(final.Data["revision"].(float64))
	var activity store.TaskActivity
	raw := admin.request("GET", url, "", "", 200)
	if err := json.Unmarshal([]byte(raw), &activity); err != nil || activity.Revision != ver ||
		len(activity.Progress) != 3 || !strings.Contains(activity.Progress[0].Content, "第一版") ||
		activity.Progress[1].Content != "初稿" || activity.Progress[0].Author != member.Name ||
		len(activity.Files) != 1 || activity.Files[0].Name != "report.txt" || !activity.Files[0].Output ||
		strings.Contains(raw, "storage_path") || strings.Contains(raw, "claim_id") {
		t.Fatal(raw, err)
	}
	if !strings.Contains(user.request("GET", "/api/task-board?filter=submitted", "", "", 200), "设计") {
		t.Fatal("submission no longer visible")
	}
	if strings.Contains(user.request("GET", "/api/task-board?filter=review", "", "", 200), "设计") {
		t.Fatal("submission appears as review")
	}
	fileURL := fmt.Sprintf("/api/files/%d", report)
	other.request("GET", fileURL, "", "", 403)
	other.request("GET", url, "", "", 404)
	if body := admin.request("GET", fileURL, "", "", 200); body != "a real deliverable" {
		t.Fatalf("missing content %q", body)
	}

	review := fmt.Sprintf(`{"task_id":%d,"expected_revision":%d,"reason":"增加移动版"}`, id, ver)
	success(admin.tool("reject_task", review, "reject"))
	original := ver
	task, err := db.TaskByID(ctx, id)
	if err != nil || task.Status != store.TaskInProgress {
		t.Fatal(task, err)
	}
	ver = task.Revision
	revised := success(user.tool("update_my_task_status", strings.Replace(deliver(""), "第一版", "第二版", 1), "revised"))
	queued, err := db.DueEvents(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(queued) != 2 || queued[0].ReviewTaskID() != id || queued[1].ReviewTaskID() != id || queued[0].SourceKey == queued[1].SourceKey {
		t.Fatalf("each revision needs its own notification %v %v", queued, err)
	}
	accept := func(v int64) string {
		return fmt.Sprintf(`{"task_id":%d,"expected_revision":%d,"comment":"通过"}`, id, v)
	}
	if r := admin.tool("accept_task", accept(original), "stale-review"); r.Status != "rejected" {
		t.Fatal(r)
	}
	success(admin.tool("accept_task", accept(int64(revised.Data["revision"].(float64))), "accept"))
	if !strings.Contains(user.request("GET", "/api/task-board?filter=history", "", "", 200), `"status":"accepted"`) {
		t.Fatal("missing archived task")
	}
}
