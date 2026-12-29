package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zdypro888/nbco/store"
)

func TestWorkerReceivesLatestReviewAfterLongLogs(t *testing.T) {
	db, boss, outsider := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	worker, _, err := db.CreateWorker(ctx, "资料助手", boss.ID)
	must(err)
	actor, owner, other := newTeamClient(t, db, worker), newTeamClient(t, db, boss), newTeamClient(t, db, outsider)
	project, err := db.CreateProject(ctx, "交付", "", boss.ID)
	must(err)
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssignerID: boss.ID, AssigneeID: worker.ID, Title: "核对附件"})
	must(err)
	must(db.AddProgress(ctx, task.ID, worker.ID, "🔍 验收未通过：这是普通进度"))
	query := fmt.Sprintf("/api/task-board?q=%%23%d&filter=", task.ID)
	board := func(filter string) taskJSON {
		t.Helper()
		var list struct {
			Tasks []taskJSON `json:"tasks"`
		}
		must(json.Unmarshal([]byte(owner.request("GET", query+filter, "", "", 200)), &list))
		if len(list.Tasks) != 1 || list.Tasks[0].ID != task.ID {
			t.Fatal("missing task", filter)
		}
		return list.Tasks[0]
	}
	var want string
	long := strings.Repeat("核", 11994) + "\n请核对链接"
	for i, reason := range []string{"请补齐缺失的署名", long, ""} {
		var result struct {
			Run struct {
				ID       int64  `json:"id"`
				TaskID   int64  `json:"task_id"`
				Claim    string `json:"claim_id"`
				Feedback string `json:"review_feedback"`
			} `json:"run"`
			History []string `json:"history"`
		}
		next := "/api/worker/next?engine=builtin"
		if i == 2 {
			next += "&feedback=separate"
		}
		raw := actor.request("GET", next, "", "", 200)
		must(json.Unmarshal([]byte(raw), &result))
		r, h := result.Run, result.History
		if r.TaskID != task.ID || r.Claim == "" || r.Feedback != want || len(h) == 0 || len(h) > workerHistoryEntries {
			t.Fatalf("worker context invalid at round %d, feedback length=%d, history=%d", i, utf8.RuneCountInString(r.Feedback), len(h))
		}
		if want != "" {
			if i == 2 {
				if !strings.HasPrefix(h[len(h)-1], "最新记录 ") || strings.Contains(strings.Join(h, ""), "验收未通过") {
					t.Fatal("new client received duplicate or stale feedback in history")
				}
			} else if len(h) < 2 || h[len(h)-1] != want || !strings.HasPrefix(h[len(h)-2], "最新记录 ") {
				t.Fatal("older clients must also get review and newest log")
			}
			if utf8.RuneCountInString(strings.Join(h, "")) > workerHistoryTotalRunes {
				t.Fatal("history exceeds budget")
			}
			for _, line := range h {
				if utf8.RuneCountInString(line) > workerHistoryLineRunes {
					t.Fatal("line exceeds budget")
				}
			}
		}
		payload := fmt.Sprintf(`{"run_id":%d,"claim_id":%q,"finalization_id":"deliver:%d","outcome":"succeeded","summary":"可验收"}`, r.ID, r.Claim, i)
		actor.request("POST", "/api/worker/submit", payload, "", 200)
		row := board("all")
		if row.Status != "done" || (row.LastRejection == nil) != (want == "") {
			t.Fatal("resubmission lost the previous decision or promoted a note")
		}
		if reason == "" {
			_, _, err = db.ReviewTask(ctx, task.ID, row.Revision, boss.ID, store.TaskOutcomeAccepted, "全部通过")
			must(err)
			if board("history").LastRejection != nil {
				t.Fatal("resolved feedback shown after acceptance")
			}
			_, feedback, err := db.LatestTaskUpdates(ctx, []int64{task.ID})
			must(err)
			if len(feedback) != 0 {
				t.Fatal("acceptance did not supersede a previous rejection")
			}
			break
		}
		_, _, err = db.ReviewTask(ctx, task.ID, row.Revision, boss.ID, store.TaskOutcomeRejected, reason)
		must(err)
		want = "🔍 验收未通过：" + reason
		row = board("all")
		if row.LastRejection == nil || row.LastRejection.ID != row.LatestProgressID || row.LastRejection.Content != want || row.LastRejection.Author != boss.Name {
			t.Fatal("wrong rejection in board")
		}
		_, err = db.Pool().Exec(ctx, `INSERT INTO task_progress(task_id,author_id,content)
			SELECT $1,$2,repeat('历史记录',620) FROM generate_series(1,32)`, task.ID, worker.ID)
		must(err)
		must(db.AddProgress(ctx, task.ID, boss.ID, "最新记录 "+strings.Repeat("资料", 1300)))
		row = board("all")
		if row.LastRejection == nil || row.LastRejection.ID == row.LatestProgressID || row.LastRejection.Content != want {
			t.Fatal("review not pinned independently of new progress")
		}
		if raw := other.request("GET", query+"all", "", "", 200); strings.Contains(raw, reason) {
			t.Fatal("review escaped task visibility")
		}
	}
}
