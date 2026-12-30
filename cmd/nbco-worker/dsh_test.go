package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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

// Opt-in, offline protocol check. No prompt, workspace data or real account
// is sent. Use an empty DSH profile tree, also when running on a developer Mac.
func TestDSHNativeHandshakeAndResume(t *testing.T) {
	bin := os.Getenv("NBCO_TEST_DSH_BIN")
	if bin == "" {
		t.Skip("set NBCO_TEST_DSH_BIN to an installed DSH binary for a local ACP check")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DSH_HOME", filepath.Join(home, ".dsh"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var ref string
	for i := range 2 {
		s, err := startDSH(ctx, bin, home)
		if err != nil {
			t.Fatal(err)
		}
		next, err := s.open(ctx, home, ref, "")
		s.Kill()
		if err != nil || next == "" || i == 1 && next != ref {
			t.Fatalf("step %d, session not retained: %v", i, err)
		}
		ref = next
	}
}

// This subprocess is an ACP peer, not a model. It checks the actual wire
// protocol, including cancellations, and deliberately emits private events.
func TestDSHFixtureServer(t *testing.T) {
	if os.Getenv("NBCO_DSH_FIXTURE_CHILD") != "1" {
		return
	}
	defer os.Exit(0)
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	send := func(data map[string]any) {
		data["jsonrpc"] = "2.0"
		if out.Encode(data) != nil {
			os.Exit(2)
		}
	}
	logEvent := func(name string) {
		f, err := os.OpenFile(os.Getenv("NBCO_DSH_EVENTS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(3)
		}
		fmt.Fprintln(f, name)
		f.Close()
	}
	id := "b06fff97-d18e-40ba-b790-bb3de3573900"
	update := func(ref string, payload map[string]any) {
		send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": ref, "update": payload}})
	}
	chunk := func(ref, kind, value string) {
		update(ref, map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": value}})
	}
	const model = `["local","lab/chat"]`
	modelOptions := func(current string) []any {
		group := map[string]any{"group": "local", "name": "Local", "options": []any{
			map[string]any{"name": "Lab", "value": model},
		}}
		return []any{map[string]any{"type": "select", "category": "model", "id": "model-selection", "name": "Model",
			"currentValue": current, "options": []any{group}}}
	}
	for {
		var msg struct {
			Method string
			ID     json.RawMessage
			Params struct {
				ProtocolVersion int
				SessionID       string
				ConfigID, Value string
				CWD             string
				Prompt          []struct{ Type, Text string }
			}
			Result struct{ Outcome struct{ Outcome string } }
		}
		if in.Decode(&msg) != nil {
			return
		}
		ok := func(result map[string]any) { send(map[string]any{"id": msg.ID, "result": result}) }
		p := msg.Params
		if p.SessionID != "" && p.SessionID != id {
			os.Exit(4)
		}
		if msg.Method != "" {
			logEvent(msg.Method)
		}
		switch msg.Method {
		case "initialize":
			ok(map[string]any{"protocolVersion": p.ProtocolVersion, "agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": struct{}{}, "close": struct{}{}}}, "authMethods": []any{}})
		case "session/new", "session/resume":
			if !filepath.IsAbs(p.CWD) || msg.Method == "session/resume" && p.SessionID != id {
				os.Exit(5)
			}
			if msg.Method == "session/new" {
				ok(map[string]any{"sessionId": id, "configOptions": modelOptions("default")})
			} else {
				ok(map[string]any{"configOptions": modelOptions(model)})
			}
		case "session/set_config_option":
			if p.ConfigID != "model-selection" || p.Value != model || p.SessionID != id {
				os.Exit(8)
			}
			selected := model
			if os.Getenv("NBCO_DSH_TEST_MODE") == "mismatch" {
				selected = "default"
			}
			ok(map[string]any{"configOptions": modelOptions(selected)})
		case "session/prompt":
			if p.SessionID != id || len(p.Prompt) != 1 || p.Prompt[0].Type != "text" {
				os.Exit(6)
			}
			mode := os.Getenv("NBCO_DSH_TEST_MODE")
			if mode == "hang" {
				continue
			}
			chunk("foreign", "agent_message_chunk", "private-foreign\n")
			chunk(id, "agent_thought_chunk", "private-thought\n")
			update(id, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "one", "title": "private-tool", "status": "in_progress", "rawInput": "private-input"})
			update(id, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "one", "status": "completed", "rawOutput": "private-output"})
			if mode == "permission" {
				send(map[string]any{"method": "session/request_permission", "id": 999, "params": map[string]any{"sessionId": id, "toolCall": map[string]any{"toolCallId": "two", "title": "private-permission"}, "options": []any{}}})
				// Deliberately never return a prompt response.
				continue
			}
			nonce := regexp.MustCompile(`\[\[NBCO_SUMMARY:([[:xdigit:]]+)\]\]`).FindStringSubmatch(p.Prompt[0].Text)
			if len(nonce) != 2 {
				os.Exit(7)
			}
			chunk(id, "agent_message_chunk", "[[NBCO_SUMMARY:"+nonce[1]+"]]\n已核")
			chunk(id, "agent_message_chunk", "验\n[[NBCO_LESSONS:"+nonce[1]+"]]\n已记录\n[[NBCO_END:"+nonce[1]+"]]")
			if mode == "disconnect" {
				return
			}
			reason := "end_turn"
			if mode == "truncated" {
				reason = "max_tokens"
			}
			ok(map[string]any{"stopReason": reason})
		case "":
			if string(msg.ID) == "999" && msg.Result.Outcome.Outcome == "cancelled" {
				logEvent("permission-cancelled")
			}
		case "session/close":
			ok(map[string]any{})
		}
	}
}

func dshFixture(t *testing.T) (bin, events string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("ACP test executable wrapper requires a POSIX shell")
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, events = filepath.Join(dir, "dsh"), filepath.Join(dir, "events")
	t.Setenv("NBCO_DSH_FIXTURE_BIN", exe)
	t.Setenv("NBCO_DSH_EVENTS", events)
	t.Setenv("NBCO_DSH_TEST_MODE", "success")
	t.Setenv("DSH_HOME", dir)
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo fixture; exit 0; fi
[ "$#" = 1 ] && [ "$1" = acp ] || exit 4
export NBCO_DSH_FIXTURE_CHILD=1 GORACE=atexit_sleep_ms=0
exec "$NBCO_DSH_FIXTURE_BIN" -test.run '^TestDSHFixtureServer$'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return bin, events
}

func TestDSHInteractiveTurn(t *testing.T) {
	for _, mode := range []string{"success", "permission", "truncated", "disconnect", "hang"} {
		t.Run(mode, func(t *testing.T) {
			bin, events := dshFixture(t)
			t.Setenv("NBCO_DSH_TEST_MODE", mode)
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			s, err := startDSH(ctx, bin, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Kill()
			id, err := s.open(ctx, dir, "", "")
			if err != nil || id == "" {
				t.Fatal(id, err)
			}
			if mode == "hang" {
				go func() {
					for ctx.Err() == nil {
						data, _ := os.ReadFile(events)
						if bytes.Contains(data, []byte("session/prompt")) {
							cancel()
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			m := newCompletionMarks()
			screen, err := s.submitAndWait(ctx, buildPromptWithMarks(&Run{}, nil, nil, m), waitOpts{})
			s.Kill()
			data, _ := os.ReadFile(events)
			if strings.Contains(screen+s.Screen(), "private-") || err != nil && screen != "" {
				t.Fatalf("unsafe screen: %q", screen)
			}
			switch mode {
			case "success":
				res, _, ok := parseCompletionWithMarks(screen, m)
				if err != nil || !ok || res != "已核验" || !strings.Contains(s.Screen(), "调用 1 次，完成 1 次") || strings.Contains(s.Screen(), res) {
					t.Fatal(err, screen)
				}
			case "permission":
				if !errors.Is(err, errDSHPermission) || !bytes.Contains(data, []byte("permission-cancelled")) {
					t.Fatalf("permission not refused: %v %s", err, data)
				}
			case "hang":
				if !errors.Is(err, context.Canceled) || !bytes.Contains(data, []byte("session/cancel")) {
					t.Fatalf("missing bounded cancellation: %v %s", err, data)
				}
			default:
				if err == nil || ctx.Err() != nil {
					t.Fatal("accepted partial completion", err)
				}
			}
		})
	}
}

// Exercise the real Worker, supervisor, HTTP claim and database. No model
// provider or live Worker participates in the test.
func TestDSHClaimReviewResumeAndPause(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := openWorkerHTTPStore(t, ctx)
	bin, events := dshFixture(t)
	owner, err := db.CreateUser(ctx, "业务组", true, store.Identity{Provider: "api", ExternalID: "admin"})
	must(err)
	user, code, err := db.CreateWorker(ctx, "查验员", owner.ID)
	must(err)
	var calls atomic.Int32
	reviewer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(raw, []byte("report_worker_assessment")) || bytes.Contains(raw, []byte("private-")) || !bytes.Contains(raw, []byte("已核验")) {
			t.Error("unexpected model input")
			http.Error(w, "unexpected", 400)
			return
		}
		n := calls.Add(1)
		decision := `{"status":"pass","signature":"verified","reason":"符合要求","guidance":""}`
		if n == 1 {
			decision = `{"status":"revise","signature":"check","reason":"需复核","guidance":"再核对一次"}`
		}
		fn := callTool(fmt.Sprintf("review-%d", n), "report_worker_assessment", decision)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": fn}}})
	}))
	defer reviewer.Close()
	llm := httpapi.LLMConfig{Provider: "openai", OpenAIAPI: "chat_completions", BaseURL: reviewer.URL + "/v1", Model: "local-test", APIKey: "fixture", TimeoutMS: 3000}
	server := httpapi.New(db, nil, tools.Deps{Store: db, TZ: time.UTC}, nil, llm, t.TempDir(), t.TempDir(), "", nil)
	host := httptest.NewServer(server.Handler())
	defer host.Close()
	bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
	must(err)
	worker := newWorker(Config{Server: host.URL, Token: bound.Token, WorkerID: user.ID, WorkerName: user.Name, Engine: workerproto.EngineDSH, Bin: bin})
	for i, mode := range []string{"success", "success", "permission"} {
		t.Setenv("NBCO_DSH_TEST_MODE", mode)
		run, err := db.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: user.ID, RequestedBy: owner.ID, Executor: workerproto.ExecutorAgent, Title: "查验", Goal: "检查文件", Acceptance: "给出结果", ScopeType: "project", ScopeKey: "project:fixture"})
		must(err)
		ran, err := worker.RunOnce(ctx)
		must(err)
		result, err := db.WorkerRunByID(ctx, run.ID)
		must(err)
		if !ran || result.Failures != 0 || strings.Contains(result.Summary, "private-") {
			t.Fatalf("case %d: ran=%t status=%s failure=%s", i, ran, result.Status, result.LastError)
		}
		if mode == "permission" {
			var question string
			must(db.Pool().QueryRow(ctx, `SELECT content FROM worker_run_progress WHERE run_id=$1 ORDER BY id DESC LIMIT 1`, run.ID).Scan(&question))
			if result.Status != store.WorkerRunAwaitingInput || result.Summary != "" || !strings.Contains(question, "额外权限") || strings.Contains(question, "private-") {
				t.Fatalf("permission did not pause cleanly: status=%s question=%q", result.Status, question)
			}
		} else if result.Status != store.WorkerRunCompleted || result.Summary != "已核验" || calls.Load() != int32(i+2) {
			t.Fatalf("case %d: status=%s review count=%d", i, result.Status, calls.Load())
		}
	}
	logs, err := os.ReadFile(events)
	must(err)
	trace := string(logs)
	if strings.Count(trace, "session/new") != 1 || strings.Count(trace, "session/resume") != 2 || strings.Count(trace, "session/prompt") != 4 || calls.Load() != 3 {
		t.Fatalf("unexpected replay/review: %d %s", calls.Load(), trace)
	}
}

func TestDSHConfiguredModelMustBeConfirmed(t *testing.T) {
	for _, tc := range []struct {
		mode, model        string
		resume, change, ok bool
	}{
		{"default", "", false, false, true},
		{"configured", "local/lab/chat", false, true, true},
		{"resume", "local/lab/chat", true, false, true},
		{"absent", "local/Lab", false, false, false},
		{"mismatch", "local/lab/chat", false, true, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			bin, events := dshFixture(t)
			t.Setenv("NBCO_DSH_TEST_MODE", tc.mode)
			w := newWorker(Config{Engine: workerproto.EngineDSH, Bin: bin, DSHModel: tc.model})
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			dir := t.TempDir()
			task := &Run{Session: SessionInfo{Engine: workerproto.EngineDSH, Workdir: dir}}
			if tc.resume {
				task.Session.EngineRuntimeFingerprint = w.engineRuntimeFingerprint(dir, nil)
				task.Session.EngineSessionRef = "b06fff97-d18e-40ba-b790-bb3de3573900"
			}
			s, _, err := w.startInteractive(ctx, task, dir, nil)
			if s != nil {
				s.Kill()
			}
			logs, readErr := os.ReadFile(events)
			if readErr != nil || (err == nil) != tc.ok || bytes.Contains(logs, []byte("session/set_config_option")) != tc.change || bytes.Contains(logs, []byte("session/prompt")) {
				t.Fatalf("model check: %v %s %v", err, logs, readErr)
			}
			if tc.ok {
				w.cfg.DSHModel = "another/provider"
				if w.engineRuntimeFingerprint(dir, nil) == task.Session.EngineRuntimeFingerprint {
					t.Fatal("reused a session after model change")
				}
			}
		})
	}
}
