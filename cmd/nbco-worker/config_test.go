package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigPathOverrideAndEnv(t *testing.T) {
	t.Setenv(workerConfigEnv, "/tmp/env-worker.json")
	if got := configPath("/tmp/flag-worker.json"); got != "/tmp/flag-worker.json" {
		t.Fatalf("flag config path = %q", got)
	}
	if got := configPath(""); got != "/tmp/env-worker.json" {
		t.Fatalf("env config path = %q", got)
	}
}

func TestSaveConfigCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workers", "front.json")
	cfg := Config{Server: "https://nbco.example.com", Token: "tok", WorkerID: 9, WorkerName: "front", Engine: "claude"}
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("config mode = %o, want 600", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got Config
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.WorkerID != cfg.WorkerID || got.WorkerName != cfg.WorkerName || got.Token != cfg.Token {
		t.Fatalf("config = %+v", got)
	}
}

func TestSaveConfigTightensExistingFilePermissions(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Windows does not expose POSIX permission bits")
	}
	path := filepath.Join(t.TempDir(), "worker.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(path, Config{Server: "https://nbco.example.com", Token: "secret"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %o, want 600", got)
	}
}

func TestServiceNameDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := serviceName(filepath.Join(home, ".nbco-worker.json"), ""); got != "nbco-worker" {
		t.Fatalf("default service name = %q", got)
	}
	got := serviceName(filepath.Join(home, ".config", "nbco", "workers", "Front End.json"), "")
	if got != "nbco-worker-front-end" {
		t.Fatalf("named config service = %q", got)
	}
	if got := serviceName("/x/y.json", "Reviewer #1"); got != "reviewer-1" {
		t.Fatalf("override service name = %q", got)
	}
}

func TestServiceStatusKeepsSystemdStateCodes(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("uses POSIX process statuses")
	}
	for _, tc := range []struct {
		platform, command string
		code              int
		hint              string
	}{
		{"linux", "exit 3", 3, "未处于运行状态"},
		{"linux", "exit 4", 4, "未找到工作机系统服务"},
		{"linux", "exit 1", 1, "查询系统服务失败"},
		{"darwin", "exit 3", 1, "查询系统服务失败"},
	} {
		err := exec.Command("/bin/sh", "-c", tc.command).Run()
		if code, hint := serviceStatusError(tc.platform, err); code != tc.code || !strings.Contains(hint, tc.hint) {
			t.Fatalf("%s %s: %d %s", tc.platform, tc.command, code, hint)
		}
	}
	if code, hint := serviceStatusError("linux", os.ErrPermission); code != 1 || !strings.Contains(hint, os.ErrPermission.Error()) {
		t.Fatal("a real query failure must keep its cause")
	}
}

func TestLaunchAgentPreservesOnlyMatchingInstallation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const name = "Reviewer #1"
	current, legacy := "app.nbco.worker.reviewer-1", "com.zdypro.reviewer-1"
	path := func(label string) string { return filepath.Join(dir, label+".plist") }
	check := func(want string) {
		t.Helper()
		label, plist, err := launchAgent(name)
		if err != nil || label != want || plist != path(want) {
			t.Fatalf("label=%q plist=%q err=%v", label, plist, err)
		}
	}
	put := func(label string) {
		t.Helper()
		if err := os.WriteFile(path(label), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("com.zdypro.other")
	check(current)
	put(legacy)
	check(legacy)
	put(current)
	if _, _, err := launchAgent(name); err == nil {
		t.Fatal("two active labels silently accepted")
	}
	if err := os.Remove(path(legacy)); err != nil {
		t.Fatal(err)
	}
	check(current)
	if err := os.Mkdir(path(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := launchAgent(name); err == nil {
		t.Fatal("non-file accepted")
	}
}
