package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zdypro888/nbco/store"
)

func TestDispatchBriefPreservesGoalAndAcceptance(t *testing.T) {
	text := dispatchBrief("复核交付", "须在客户要求的平台实测", strings.Repeat("说明", 3000), "附运行记录 <think>隐藏片段</think> token=private-material")
	if utf8.RuneCountInString(text) > 2400 || !strings.Contains(text, "须在客户要求的平台实测") || !strings.Contains(text, "附运行记录") ||
		strings.Contains(text, "隐藏片段") || strings.Contains(text, "private-material") {
		t.Fatal("long description obscured the goal or checks, or private text was sent")
	}
}

func TestDispatchMaterialUsesAuthorizedEvidence(t *testing.T) {
	f := newPlanningFixture(t, false)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	other := mkToolsUser(t, f.s, "another", false)
	outsider, _, err := f.s.CreateWorker(ctx, "do not match", other.ID)
	must(err)
	_, err = f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: outsider.ID, Engine: "foreign-engine"})
	must(err)
	unknown, err := f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: f.a.ID, Engine: "builtin", Capabilities: []string{"python"}})
	must(err)
	if unknown.OS != "" || unknown.Arch != "" {
		t.Fatal("hub platform leaked into old client's report")
	}
	_, err = f.s.UpsertWorkerCapability(ctx, store.WorkerCapabilityInput{WorkerID: f.b.ID, Engine: "builtin", OS: "darwin", Arch: "arm64", Hostname: "hidden-host", Workdir: "private-path", Metadata: []byte(`{"args":"private-args"}`), Capabilities: []string{"tesseract"}})
	must(err)
	for _, u := range []*store.User{outsider, f.a, f.b} {
		must(f.s.WorkerHeartbeat(ctx, u.ID))
	}
	input, err := f.s.CreateFile(ctx, &store.File{Source: "test", OriginalName: "private-name.png", MIMEType: "IMAGE/PNG; name=private-name.png", SHA256: "private-file", StoragePath: "private-path", CreatedBy: &f.boss.ID})
	must(err)
	secret, err := f.s.CreateFile(ctx, &store.File{Source: "test", OriginalName: "other.pdf", MIMEType: "application/pdf", SHA256: "another-file", StoragePath: "another-path", CreatedBy: &other.ID})
	must(err)
	calls := 0
	d := Deps{Store: f.s, SubcallAI: func(ctx context.Context, u *store.User, req SubcallRequest) (string, error) {
		calls++
		for _, want := range []string{"读出扫描件中的文字", `"file_types":["image/png"]`, `"os":"darwin"`, `"arch":"arm64"`, "tesseract"} {
			if !strings.Contains(req.Prompt, want) {
				t.Errorf("missing %s", want)
			}
		}
		for _, bad := range []string{"private-", "hidden-host", "foreign-engine", "application/pdf"} {
			if strings.Contains(req.Prompt, bad) {
				t.Errorf("unexpected %s", bad)
			}
		}
		return fmt.Sprintf(`{"scores":[{"worker_id":%d,"score":4},{"worker_id":%d,"score":5}]}`, f.b.ID, outsider.ID), nil
	}}
	args := materialAnalysisArgs{Instruction: "读出扫描件中的文字", FileIDs: []int64{input.ID, secret.ID}}
	reply, err := startMaterialAnalysis(ctx, d, f.boss, args)
	must(err)
	if calls != 0 || !strings.Contains(reply, "无权") {
		t.Fatalf("file check did not precede matching: %q", reply)
	}
	args.FileIDs = args.FileIDs[:1]
	reply, err = startMaterialAnalysis(ctx, d, f.boss, args)
	must(err)
	if calls != 1 {
		t.Fatalf("calls: %d, result: %s", calls, reply)
	}
	run, err := f.s.ClaimNextWorkerRun(ctx, f.b.ID)
	must(err)
	if run == nil || run.TaskID == nil {
		t.Fatalf("wrong employee assigned: %s", reply)
	}
	task, err := f.s.TaskByID(ctx, *run.TaskID)
	must(err)
	if task.Kind != store.TaskKindMaterials {
		t.Fatalf("review will not teach the same task type: %s", task.Kind)
	}
	picked, err := pickOwnedWorker(ctx, d, f.boss, f.a.ID, dispatchJob{Kind: store.TaskKindMaterials}, args.FileIDs)
	must(err)
	if picked.ID != f.a.ID || calls != 1 {
		t.Fatal("explicit assignment was replanned")
	}
}
