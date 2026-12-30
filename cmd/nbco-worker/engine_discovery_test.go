package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestEngineSelectionHonorsOverridesAndShortServicePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "claude", "dsh"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 42\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	paths := enginePaths("codex", "darwin", home)
	if !slices.Contains(paths, "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex") || paths[0] != "codex" || paths[1] != filepath.Join(bin, "codex") {
		t.Fatal(paths)
	}
	cfg := Config{Engine: "claude", Bin: "original", Args: []string{"local-clause"}, BusyPattern: "old-pattern"}
	if err := selectEngine(&cfg, "codex", ""); err != nil || cfg.Engine != "codex" || cfg.Bin != filepath.Join(bin, "codex") || len(cfg.Args) > 0 || cfg.BusyPattern != "" {
		t.Fatalf("old engine state survived: %v %+v", err, cfg)
	}
	if got := installedEngines(cfg); !slices.Equal(got, []string{"codex", "claude", "dsh"}) {
		t.Fatal(got)
	}
	if err := selectEngine(&cfg, "dsh", ""); err != nil || cfg.Bin != filepath.Join(bin, "dsh") || effectiveModelSource(cfg) != "local" {
		t.Fatal(err, cfg.Bin)
	}
	if err := selectEngine(&cfg, "codex", filepath.Join(home, "missing")); err == nil || canFallbackToBuiltin(cfg) {
		t.Fatal("ignored an explicit path")
	}
	if err := selectEngine(&cfg, "custom", filepath.Join(bin, "claude")); err != nil || len(newWorker(cfg).cliArgs()) != 0 {
		t.Fatal("custom binary inherited stock flags")
	}
	if err := selectEngine(&cfg, "builtin", ""); err != nil || cfg.Bin != "builtin" || effectiveModelSource(cfg) != "central" {
		t.Fatal("builtin failed")
	}
	if !canFallbackToBuiltin(Config{Engine: "claude", Bin: "claude"}) || canFallbackToBuiltin(Config{Engine: "claude", Bin: "claude", ModelSource: "local"}) || canFallbackToBuiltin(Config{Engine: "dsh", Bin: "dsh"}) {
		t.Fatal("incorrect fallback")
	}
}

func TestWorkerCapabilityRefreshReportsOnlyChanges(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", t.TempDir())
	reports := make(chan CapabilityReport, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report CapabilityReport
		if r.URL.Path != "/api/worker/capabilities" || json.NewDecoder(r.Body).Decode(&report) != nil {
			http.Error(w, "invalid", 400)
			return
		}
		reports <- report
		w.WriteHeader(200)
	}))
	defer server.Close()
	worker := newWorker(Config{Engine: engineBuiltin, Server: server.URL, Token: "fixture", ReportTools: []string{"fixture-cli"}})
	old := worker.reportCapabilities(t.Context(), nil)
	if old == nil || len(reports) != 1 {
		t.Fatal("no initial report")
	}
	worker.reportCapabilities(t.Context(), old)
	if len(reports) != 1 {
		t.Fatal("unchanged inventory submitted twice")
	}
	path := filepath.Join(dir, "fixture-cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 41\n"), 0700); err != nil {
		t.Fatal(err)
	}
	updated := worker.reportCapabilities(t.Context(), old)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	worker.reportCapabilities(t.Context(), updated)
	if len(reports) != 3 {
		t.Fatal(len(reports))
	}
	close(reports)
	i := 0
	for report := range reports {
		if report.Engine != engineBuiltin || slices.Contains(report.Capabilities, "tool:fixture-cli") != (i == 1) {
			t.Fatalf("wrong refreshed inventory: %d %+v", i, report)
		}
		i++
	}
}
