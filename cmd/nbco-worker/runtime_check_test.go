package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestReadWorkerBinding(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{" wbc_example\r\nsecond\n", "wbc_example"},
		{"existing-token", "existing-token"},
		{"", ""},
		{strings.Repeat("X", 70000), ""},
	} {
		in, out, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer out.Close()
			_, _ = out.WriteString(tc.input)
		}()
		value, err := readWorkerBinding(in)
		in.Close()
		<-done
		if value != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("unexpected input handling, length %d, err %v", len(tc.input), err)
		}
	}
}

func TestValidateWorkerConnection(t *testing.T) {
	for _, addr := range []string{"https://nbco.example.org", "http://[::1]:18676/", "https://gateway.example.org/nbco"} {
		if err := validateWorkerConnection(addr, "binding"); err != nil {
			t.Errorf("valid address rejected: %v", err)
		}
	}
	for _, addr := range []string{"", "localhost:8080", "file:///tmp", "http://:8080", "http://name:example@hub", "https://hub/?k=example", "https://hub?", "https://hub/#example", "https://hub:bad"} {
		if err := validateWorkerConnection(addr, "binding"); err == nil || strings.Contains(err.Error(), "binding") {
			t.Error("expected address error without echoing the binding code")
		}
	}
	for _, token := range []string{"", " ", "invalid\r\n", "a\x00b"} {
		if err := validateWorkerConnection("http://localhost", token); err == nil {
			t.Error("accepted missing or malformed token")
		}
	}
}

func TestDoctorVerifiesWorkerModelRoute(t *testing.T) {
	for _, tc := range []struct {
		name, engine, source, wire string
		fail                       bool
	}{
		{"builtin", engineBuiltin, "central", "chat_completions", false},
		{"codex", "codex", "central", "responses", false},
		{"builtin native", engineBuiltin, "central", "responses", false},
		{"wrong wire", engineBuiltin, "central", "unknown", true},
		{"wrong Codex wire", "codex", "central", "chat_completions", true},
		{"missing source", "codex", "", "responses", true},
		{"wrong engine", "claude", "central", "chat_completions", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Engine: engineBuiltin, ModelSource: modelSourceLocal, Token: "fixture"}
			if tc.engine == "codex" {
				cfg.Engine = "codex"
				cfg.ModelSource = ""
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/worker/runtime" || r.URL.Query().Get("engine") != cfg.Engine ||
					(cfg.Engine == engineBuiltin && r.URL.Query().Get("responses") != "v1") {
					t.Error("doctor must only ask for the effective engine descriptor")
				}
				_ = json.NewEncoder(w).Encode(EngineRuntime{Engine: tc.engine, Source: tc.source, WireAPI: tc.wire, Model: "active", BaseURL: "/model"})
			}))
			defer srv.Close()
			cfg.Server = srv.URL
			rt, err := checkWorkerRuntime(t.Context(), cfg)
			if (err != nil) != tc.fail || (!tc.fail && (rt == nil || rt.Model != "active" || rt.BaseURL != srv.URL+"/model")) {
				t.Fatalf("runtime=%+v err=%v", rt, err)
			}
		})
	}
	for _, cfg := range []Config{{Engine: "claude"}, {Engine: "codex", ModelSource: modelSourceLocal}, {Engine: "codex", Args: []string{"custom"}}} {
		if rt, err := checkWorkerRuntime(t.Context(), cfg); rt != nil || err != nil {
			t.Fatal("local engines must skip the central model probe")
		}
	}
}

func TestWorkerDoctorChecksReviewForLocalAndCentralEngines(t *testing.T) {
	for _, tc := range []struct {
		engine, source       string
		wantExec, failReview bool
	}{
		{engineBuiltin, modelSourceCentral, true, false},
		{"codex", modelSourceCentral, true, false},
		{"codex", modelSourceLocal, false, false},
		{"claude", modelSourceLocal, false, false},
		{"claude", modelSourceLocal, false, true},
	} {
		t.Run(tc.engine+"_"+tc.source, func(t *testing.T) {
			var reviews int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				engine := r.URL.Query().Get("engine")
				if r.Method != "GET" || r.URL.Path != "/api/worker/runtime" {
					t.Error("diagnosis must never claim work or call a model")
				}
				path := "/api/worker/openai/v1"
				if engine == engineBuiltin {
					reviews++
					path = "/api/worker/llm/responses"
					if tc.failReview {
						http.Error(w, "missing service", http.StatusServiceUnavailable)
						return
					}
				} else if !tc.wantExec || engine != tc.engine {
					t.Error("local execution should stay local")
				}
				_ = json.NewEncoder(w).Encode(EngineRuntime{Engine: engine, Source: "central", WireAPI: "responses", Model: "gpt-6.3-astra", BaseURL: path})
			}))
			defer srv.Close()
			execution, review, err := checkWorkerModels(t.Context(), Config{Engine: tc.engine, ModelSource: tc.source, Token: "fixture", Server: srv.URL})
			if (err != nil) != tc.failReview || (execution != nil) != tc.wantExec || reviews != 1 || !tc.failReview && (review == nil || review.Model != "gpt-6.3-astra" || review.Engine != engineBuiltin) {
				t.Fatalf("execution=%+v review=%+v err=%v", execution, review, err)
			}
		})
	}
}

func TestCheckBoundWorkerIdentity(t *testing.T) {
	cfg := Config{WorkerID: 42}
	for _, id := range []*Identity{nil, {ID: 42}, {ID: 0, IsWorker: true}, {ID: 51, IsWorker: true}} {
		if err := checkBoundIdentity(cfg, id); err == nil {
			t.Fatalf("invalid identity accepted: %+v", id)
		}
	}
	for _, cfg := range []Config{cfg, {}} {
		if err := checkBoundIdentity(cfg, &Identity{ID: 42, IsWorker: true}); err != nil {
			t.Fatal(err)
		}
	}
	report := collectCapabilities(Config{Engine: engineBuiltin})
	if report.Metadata["worker_version"] != workerVersion() || workerVersion() == "" || report.Metadata["model_source"] != "central" || report.CLIVersion != "" {
		t.Fatal("incomplete built-in worker version or model source")
	}
}
