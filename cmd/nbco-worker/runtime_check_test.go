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
		{"wrong wire", engineBuiltin, "central", "responses", true},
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
				if r.Method != http.MethodGet || r.URL.Path != "/api/worker/runtime" || r.URL.Query().Get("engine") != cfg.Engine {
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
