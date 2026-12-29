package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/ihtml/progress"

	"github.com/zdypro888/nbco/store"
)

func TestAssistantJobsNeverConflateDispatchAndReview(t *testing.T) {
	now := time.Now().UTC()
	earlier := now.Add(-time.Minute)
	before := earlier.Add(-time.Second)
	reviewer := &store.User{ID: 5}
	task := taskJSON{ID: 10, Title: "核对", AssignerID: 6, AssigneeID: 8, Revision: 3, UpdatedAt: earlier,
		Status: store.TaskDone, Participants: []store.TaskParticipant{{UserID: reviewer.ID, Role: store.TaskParticipantReviewer}}}
	run := &workerRunJSON{Status: store.WorkerRunCompleted, WorkerID: 8, TaskRevision: &task.Revision, UpdatedAt: now}
	task.Execution = run
	job := func() progress.Job { return taskJobs([]taskJSON{task}, reviewer, now).Items[0] }
	if got := job(); got.Open != "review" || len(got.Actions) != 0 || got.Progress.Message != "已提交，等待验收" {
		t.Fatalf("review: %+v", got)
	}
	task.Participants = nil
	if job().Open != "details" {
		t.Fatal("unauthorized review")
	}
	task.Status = store.TaskInProgress
	run.Status = store.WorkerRunClaimed
	run.AvailableAt = earlier
	task.LatestProgressAt = &before
	task.latestProgressAuthor = run.WorkerID
	task.LatestProgress = "上次已完成"
	if job().Progress.Message != "工作机已领取" {
		t.Fatal("previous attempt progress leaked")
	}
	task.LatestProgressAt = &earlier
	task.LatestProgress = "核对中"
	if p := job().Progress; p.Message != "核对中" || !p.UpdatedAt.Equal(earlier) {
		t.Fatalf("heartbeat refreshed progress: %+v", p)
	}
	task.latestProgressAuthor = task.AssignerID
	if job().Progress.Message != "工作机已领取" {
		t.Fatal("owner note attributed to worker")
	}
	run.Status = store.WorkerRunRetryWait
	run.AvailableAt = now.Add(time.Minute)
	if job().Progress.RetryAt == nil {
		t.Fatal("missing retry time")
	}
	run.DispatchPaused = true
	if job().Progress.RetryAt != nil || job().Progress.Message != "已暂停派发" {
		t.Fatal("paused task is still presented as retrying")
	}
}

func TestTaskDispatchHTTP(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token, err := db.IssueAPIToken(ctx, boss.ID)
	must(err)
	other, err := db.IssueAPIToken(ctx, member.ID)
	must(err)
	project, err := db.CreateProject(ctx, "进度", "", boss.ID)
	must(err)
	worker, _, err := db.CreateWorker(ctx, "月报助手", boss.ID)
	must(err)
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: worker.ID, AssignerID: boss.ID,
		Title: "核对月报", Priority: "high", Description: "内部详细说明"})
	must(err)
	_, err = db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: boss.ID, AssignerID: boss.ID, Title: "普通任务"})
	must(err)
	h := (&Server{store: db}).Handler()
	call := func(token, path, body string, want int) string {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if rec.Result().Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s returned cacheable dispatch state (HTTP %d)", path, rec.Code)
		}
		return rec.Body.String()
	}
	const jobs = "/api/task-board?view=jobs&limit=1"
	call("", jobs, "", 401)
	call(token, jobs+"&filter=history", "", 400)
	if call(other, jobs, "", 200) != "{\"items\":[]}\n" {
		t.Fatal("unrelated jobs visible")
	}
	var page progress.JobPage
	raw := call(token, jobs, "", 200)
	if strings.Contains(raw, "内部详细说明") || strings.Contains(raw, "description") {
		t.Fatal("excessive job payload")
	}
	must(json.Unmarshal([]byte(raw), &page))
	if len(page.Items) != 1 || page.Cursor != "1" || !slices.Equal(page.Items[0].Actions, []string{progress.Pause}) || page.Items[0].ID != strconv.FormatInt(task.ID, 10) {
		t.Fatalf("jobs: %+v", page)
	}
	var second progress.JobPage
	must(json.Unmarshal([]byte(call(token, jobs+"&offset=1", "", 200)), &second))
	if len(second.Items) != 1 || len(second.Items[0].Actions) != 0 || second.Cursor != "" {
		t.Fatalf("page 2: %+v", second)
	}
	path := fmt.Sprintf("/api/tasks/%d/dispatch", task.ID)
	body := fmt.Sprintf(`{"action":"pause","version":%q}`, page.Items[0].Version)
	call("", path, body, 401)
	call(other, path, body, 404)
	call(token, path, strings.ReplaceAll(body, "pause", "accept"), 400)
	call(token, path, strings.Replace(body, "{", `{"worker_id":7,`, 1), 400)
	call(token, path, body, 200)
	call(token, path, body, 409)
	if !strings.Contains(call(token, "/api/task-board", "", 200), `"dispatch_paused":true`) {
		t.Fatal("work center did not see hold")
	}
	var held progress.JobPage
	must(json.Unmarshal([]byte(call(token, jobs, "", 200)), &held))
	if !slices.Equal(held.Items[0].Actions, []string{progress.Resume}) {
		t.Fatalf("held: %+v", held)
	}
	call(token, path, fmt.Sprintf(`{"action":"resume","version":%q}`, held.Items[0].Version), 200)
	run, err := db.ClaimNextWorkerRun(ctx, worker.ID)
	must(err)
	if run.Attempts != 1 || *run.TaskID != task.ID {
		t.Fatal("control created another task")
	}
}
