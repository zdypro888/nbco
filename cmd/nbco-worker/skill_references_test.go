package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/gateway/httpapi"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func TestScopedSkillCatalog(t *testing.T) {
	run := &Run{ID: 21, Skills: []workerproto.SkillReference{
		{ID: 7, Title: "../月报", Trigger: "数据复核", Summary: "逐项检查", Text: "核对不一致项，禁止发布"},
	}}
	other := &Run{ID: 22}
	if len(run.builtinTools()) != len(agentTools)+1 || len(other.builtinTools()) != len(agentTools) ||
		strings.Contains(agentTaskText(other, nil, nil), "load_skill") {
		t.Fatal("catalog or tool leaked to a different run")
	}
	for _, raw := range []string{`{}`, `{"skill_id":8}`, `{"skill_id":-7}`, `{"skill_id":"7"}`, `{"skill_id":7}{}`} {
		if strings.Contains(run.loadSkill(raw), "不一致项") {
			t.Fatal("invalid reference returned a method", raw)
		}
	}
	if strings.Contains(other.loadSkill(`{"skill_id":7}`), "不一致项") {
		t.Fatal("cross-task skill lookup")
	}
	for _, prompt := range []string{buildPrompt(run, nil, nil), agentTaskText(run, nil, nil)} {
		if !strings.Contains(prompt, "逐项检查") || !strings.Contains(prompt, "数据复核") || strings.Contains(prompt, "核对不一致项") {
			t.Fatal("unexpected skill contents in initial prompt", prompt)
		}
	}
	if !strings.Contains(agentTaskText(run, nil, nil), "load_skill(skill_id=7)") || !strings.Contains(buildPrompt(run, nil, nil), skillReferencePath(7)) {
		t.Fatal("missing native read affordance")
	}
	dir := t.TempDir()
	w := &Worker{}
	if err := w.prepareFiles(t.Context(), run, dir); err != nil {
		t.Fatal(err)
	}
	cleanup, err := run.stageCLISkills(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, skillReferencePath(7))
	data, err := os.ReadFile(path)
	if err != nil || string(data) != run.Skills[0].Text {
		t.Fatal(string(data), err)
	}
	if _, err = run.stageCLISkills(dir); err == nil {
		t.Fatal("replaced existing catalog")
	}
	if artifacts, err := artifactEntries(filepath.Join(dir, taskArtifactRelDir())); err != nil || len(artifacts) != 0 {
		t.Fatal("skill became a deliverable", artifacts, err)
	}
	files, _, err := workspaceSnapshot(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("skill became evidence", files, err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale reference", err)
	}
}

// Exercise both provider protocols with actual claim, dispatch, command,
// independent review and submission. Only model decisions are scripted.
func TestBuiltinLoadsChosenSkillThroughHTTP(t *testing.T) {
	for _, wire := range []string{"chat_completions", "responses"} {
		t.Run(wire, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			db := openWorkerHTTPStore(t, ctx)
			owner, err := db.CreateUser(ctx, "业务组", true, store.Identity{Provider: "api", ExternalID: "admin"})
			must(err)
			user, code, err := db.CreateWorker(ctx, "分析员", owner.ID)
			must(err)
			use, err := db.CreateSkill(ctx, "核对账目", store.NewSkillContent("账目核对", "校验金额", "明细交叉核算", "不能发起转账"), []string{"scope:worker"}, owner.ID)
			must(err)
			_, err = db.CreateSkill(ctx, "格式", store.NewSkillContent("文档排版", "检查字体", "仅排版时显示的步骤", ""), []string{"scope:worker"}, owner.ID)
			must(err)
			// More restricted hits than the catalog limit must not crowd
			// out the eligible options further down in retrieval order.
			for i, tag := range []string{"risk:high", "scope:telegram", "requires:admin_worker", "superadmin_only", "worker:admin"} {
				_, err = db.CreateSkill(ctx, fmt.Sprintf("专属%d", i), store.NewSkillContent("账目核对", "不应显示的摘要", "不能自动下发的步骤", ""), []string{tag}, owner.ID)
				must(err)
			}
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				step := calls.Add(1)
				check := func(s string, want bool) {
					if bytes.Contains(raw, []byte(s)) != want {
						t.Errorf("step %d: expected %q present=%t", step, s, want)
					}
				}
				check("仅排版时显示的步骤", false)
				check("不应显示的摘要", false)
				check("不能自动下发的步骤", false)
				check("Details only after loading.", false)
				check("明细交叉核算", step == 2 || step == 3)
				check("不能发起转账", step == 2 || step == 3)
				var name, args string
				switch step {
				case 1:
					check(localSkillDir+"/example-check/SKILL.md", true)
					check("load_skill", true)
					check("校验金额", true)
					check("检查字体", true)
					name, args = "load_skill", fmt.Sprintf(`{"skill_id":%d}`, use.ID)
				case 2:
					name, args = "run_command", `{"command":"sh `+localSkillDir+`/example-check/scripts/verify.sh"}`
					if runtime.GOOS == "windows" {
						rawArgs, _ := json.Marshal(map[string]string{"command": "type " + filepath.Join(localSkillDir, "example-check", "scripts", "verify.sh")})
						args = string(rawArgs)
					}
				case 3:
					check("verified-147", true)
					name, args = "task_done", `{"summary":"已核验"}`
				case 4:
					check("report_worker_assessment", true)
					check("verified-147", true)
					check("不计为执行或验收证据", true)
					name, args = "report_worker_assessment", `{"status":"pass","signature":"verified","reason":"结果核对完成","guidance":""}`
				default:
					t.Errorf("unexpected extra call %d", step)
					http.Error(w, "unexpected", 400)
					return
				}
				id := fmt.Sprintf("call-%d", step)
				if wire == "responses" {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": []any{
						map[string]any{"type": "function_call", "name": name, "call_id": id, "arguments": args},
					}})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": callTool(id, name, args)}}})
				}
			}))
			defer upstream.Close()
			llm := httpapi.LLMConfig{Provider: "openai", OpenAIAPI: wire, BaseURL: upstream.URL + "/v1", Model: "local-test", APIKey: "fixture", TimeoutMS: 3000}
			server := httpapi.New(db, nil, tools.Deps{Store: db, TZ: time.UTC}, nil, llm, t.TempDir(), t.TempDir(), "", nil)
			host := httptest.NewServer(server.Handler())
			defer host.Close()
			bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
			must(err)
			job, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: user.ID, RequestedBy: owner.ID, Executor: workerproto.ExecutorAgent, Title: "提交校验结果", Goal: "账目核对", Acceptance: "文档排版"})
			must(err)
			packs, err := loadLocalSkills([]string{sampleLocalSkill(t)})
			must(err)
			ran, err := newWorker(Config{Server: host.URL, Token: bound.Token, WorkerID: user.ID, WorkerName: user.Name, Engine: engineBuiltin, localSkills: packs}).RunOnce(ctx)
			must(err)
			result, err := db.WorkerRunByID(ctx, job.ID)
			must(err)
			if !ran || calls.Load() != 4 || result.Status != store.WorkerRunCompleted || result.Summary != "已核验" {
				t.Fatalf("ran=%t calls=%d status=%s failure=%s", ran, calls.Load(), result.Status, result.LastError)
			}
		})
	}
}
