package httpapi

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestWebMaterialReceipt(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	ctx := t.Context()
	const endpoint = "/api/admin/workflows/start"
	fileID := admin.upload("合同.md", "to review", "file1")
	admin.upload("不分析.md", "leave out", "file2")
	body := fmt.Sprintf(`{"name":"material_intake","args":{"instruction":"整理交付日期","file_ids":[%d]}}`, fileID)
	user.request("POST", endpoint, body, "not-allowed", 403)
	call := func(key string) teamResponse {
		t.Helper()
		var r teamResponse
		if err := json.Unmarshal([]byte(admin.request("POST", endpoint, body, key, 200)), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := call("no-worker"); r.Status != "rejected" || r.Result == "" || r.Data != nil {
		t.Fatalf("expected rejection, got %+v", r)
	}
	if _, _, err := db.CreateWorker(ctx, "提取助手", boss.ID); err != nil {
		t.Fatal(err)
	}
	if r := call("no-worker"); r.Status != "rejected" {
		t.Fatal("replayed rejection executed later")
	}
	r := call("queued")
	task, ok := r.Data["task_id"].(float64)
	if !ok || task < 1 || r.Status != "accepted" {
		t.Fatalf("missing acceptance %+v", r)
	}
	if again := call("queued"); again.Data["task_id"] != task {
		t.Fatal("lost original workflow receipt")
	}
	files, err := db.TaskFileAttachments(ctx, int64(task))
	if err != nil || len(files) != 1 || files[0].ID != fileID {
		t.Fatalf("input files %+v, err %v", files, err)
	}
	var count int
	if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM worker_runs WHERE task_id IS NOT NULL").Scan(&count); err != nil || count != 1 {
		t.Fatalf("runs %d, err %v", count, err)
	}
}
