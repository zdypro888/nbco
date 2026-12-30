package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/gateway/httpapi"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

type researchFixture struct{ calls atomic.Int32 }

func (*researchFixture) String() string { return "worker-test" }
func (f *researchFixture) Run(_ context.Context, in toolbox.Request, _ toolbox.Fetch) (toolbox.Result, error) {
	if in.Mode != "browser" || in.Browser == nil || len(in.Browser.Actions) != 0 || in.Browser.Screenshot {
		return toolbox.Result{}, fmt.Errorf("not a read")
	}
	f.calls.Add(1)
	return toolbox.Result{Page: &toolbox.Page{URL: in.Browser.URL, Status: 200, Text: "source-2468"}}, nil
}

func TestWorkerResearchRequiresCurrentClaim(t *testing.T) {
	ctx := t.Context()
	s := openWorkerHTTPStore(t, ctx)
	admin, err := s.CreateUser(ctx, "operator", true, store.Identity{Provider: "tools", ExternalID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	user, code, err := s.CreateWorker(ctx, "researcher", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	box := &researchFixture{}
	server := httpapi.New(s, nil, tools.Deps{Store: s, TZ: time.UTC, Toolbox: box}, nil, httpapi.LLMConfig{}, t.TempDir(), t.TempDir(), "", nil)
	host := httptest.NewServer(server.Handler())
	defer host.Close()
	bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(host.URL, bound.Token)
	job, err := s.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: user.ID, RequestedBy: admin.ID, Executor: workerproto.ExecutorAgent, Title: "资料核对", Goal: "核实已发布的信息"})
	if err != nil {
		t.Fatal(err)
	}
	run, _, _, err := c.Next(ctx, engineBuiltin)
	if err != nil || run == nil || len(run.Research) != 3 || len(run.builtinTools()) != len(agentTools)+3 {
		t.Fatal(err, run)
	}
	for _, name := range []string{"run_code", "browser_action", "get_script_tool", "run_command"} {
		if run.hasResearchTool(name) {
			t.Fatal(name)
		}
	}
	call := toolCallFunc{Name: "browse_web", Arguments: `{"url":"https://example.org/"}`}
	if out := c.research(ctx, run, call); !strings.Contains(out, "source-2468") {
		t.Fatal(out)
	}
	for _, name := range []string{"fetch_url", "search_web"} {
		if out := c.research(ctx, run, toolCallFunc{Name: name, Arguments: `{}`}); !strings.Contains(out, "rejected") {
			t.Fatal(name, out)
		}
	}
	forged := *run
	forged.ClaimID = "wrong"
	if strings.Contains(c.research(ctx, &forged, call), "source-2468") {
		t.Fatal("wrong claim accepted")
	}
	if err := s.ReleaseWorkerRunClaim(ctx, job.ID, user.ID, run.ClaimID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.research(ctx, run, call), "source-2468") || box.calls.Load() != 1 {
		t.Fatal("released run kept authority")
	}
}

func TestBuiltinResearchThroughBothProtocols(t *testing.T) {
	for _, wire := range []string{"responses", "chat_completions"} {
		t.Run(wire, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			s := openWorkerHTTPStore(t, ctx)
			admin, err := s.CreateUser(ctx, "owner", true, store.Identity{Provider: "api", ExternalID: "owner"})
			if err != nil {
				t.Fatal(err)
			}
			user, code, err := s.CreateWorker(ctx, "assistant", admin.ID)
			if err != nil {
				t.Fatal(err)
			}
			box := &researchFixture{}
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				var name, args string
				step := calls.Add(1)
				switch step {
				case 1:
					for _, want := range []string{"search_web", "browse_web", "fetch_url"} {
						if !bytes.Contains(b, []byte(want)) {
							t.Error("missing", want)
						}
					}
					for _, deny := range []string{"browser_action", "run_code", "claim_id"} {
						if bytes.Contains(b, []byte(deny)) {
							t.Error("exposed", deny)
						}
					}
					name, args = "browse_web", `{"url":"https://example.org/"}`
				case 2:
					if !bytes.Contains(b, []byte("source-2468")) {
						t.Error("no source in transcript")
					}
					name, args = "task_done", `{"summary":"已根据 https://example.org/ 核对 source-2468"}`
				case 3:
					if !bytes.Contains(b, []byte("report_worker_assessment")) {
						t.Error("missing independent review")
					}
					name, args = "report_worker_assessment", `{"status":"pass","signature":"verified","reason":"source matches","guidance":""}`
				default:
					t.Error("unexpected step", step)
					w.WriteHeader(400)
					return
				}
				id := fmt.Sprintf("call-%d", step)
				if wire == "responses" {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": []any{map[string]any{"type": "function_call", "name": name, "call_id": id, "arguments": args}}})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": callTool(id, name, args)}}})
				}
			}))
			defer upstream.Close()
			llm := httpapi.LLMConfig{Provider: "openai", OpenAIAPI: wire, BaseURL: upstream.URL + "/v1", Model: "fixture", APIKey: "fixture", TimeoutMS: 3000}
			server := httpapi.New(s, nil, tools.Deps{Store: s, TZ: time.UTC, Toolbox: box}, nil, llm, t.TempDir(), t.TempDir(), "", nil)
			host := httptest.NewServer(server.Handler())
			defer host.Close()
			bound, err := newClient(host.URL, "").RedeemBindCode(ctx, code)
			if err != nil {
				t.Fatal(err)
			}
			job, err := s.CreateWorkerRun(ctx, store.WorkerRunSpec{WorkerID: user.ID, RequestedBy: admin.ID, Executor: workerproto.ExecutorAgent, Title: "公开资料", Goal: "核实公开内容", Acceptance: "注明来源"})
			if err != nil {
				t.Fatal(err)
			}
			ran, err := newWorker(Config{Server: host.URL, Token: bound.Token, WorkerID: user.ID, WorkerName: user.Name, Engine: engineBuiltin}).RunOnce(ctx)
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.WorkerRunByID(ctx, job.ID)
			if err != nil || !ran || box.calls.Load() != 1 || result.Status != store.WorkerRunCompleted || calls.Load() != 3 {
				t.Fatalf("status=%s failure=%s calls=%d err=%v", result.Status, result.LastError, calls.Load(), err)
			}
		})
	}
}
