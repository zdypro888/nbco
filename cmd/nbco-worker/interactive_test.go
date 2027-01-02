package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestClaudeExplicitSessionIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY fixture requires a POSIX shell")
	}
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(home, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo fixture; exit 0; fi\nprintf '%s\\n' \"$@\" > .launch-args\nprintf '─────\\n❯ \\n─────\\n'\nexec sleep 20\n"), 0700); err != nil {
		t.Fatal(err)
	}
	w := newWorker(Config{Engine: "claude", Bin: bin})
	task := &Run{Session: SessionInfo{Engine: "claude"}}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	launch := func() []string {
		t.Helper()
		s, _, err := w.startInteractive(ctx, task, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Kill()
		args, err := os.ReadFile(filepath.Join(dir, ".launch-args"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(args))
	}
	args := launch()
	ref := task.Session.EngineSessionRef
	if uuid.Validate(ref) != nil || !containsAllInOrder(args, "--session-id", ref) || slices.Contains(args, "--resume") {
		t.Fatalf("no explicit identity: %v", args)
	}
	task.Session.Workdir = dir
	if args := launch(); !containsAllInOrder(args, "--resume", ref) || slices.Contains(args, "--session-id") || task.Session.EngineSessionRef != ref {
		t.Fatalf("resume changed the identity: %v", args)
	}
	task.Session.Engine = "codex"
	if inv := w.cliInvocationFor(task.Session, dir, nil); inv.ResumeRef != "" {
		t.Fatal("engine mismatch resumed")
	}
	task.Session.Engine = "claude"
	if inv := w.cliInvocationFor(task.Session, t.TempDir(), nil); inv.ResumeRef != "" {
		t.Fatal("different workspace resumed")
	}
}

func TestCodexSessionNeedsExactPrompt(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	start := time.Now()
	marker := completionPromptEchoMark(newCompletionMarks())
	write := func(file, cwd, source, role, text string, when time.Time) string {
		t.Helper()
		id := uuid.NewString()
		body := fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":%q,"cwd":%q,"source":%s}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":%q,"content":[{"type":"input_text","text":%q}]}}`+"\n",
			when.Format(time.RFC3339Nano), id, cwd, source, role, text)
		if err := os.WriteFile(filepath.Join(root, file+".jsonl"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	check := func(want string) {
		t.Helper()
		if got, err := latestJSONLSessionRef(root, dir, start, marker); err != nil || got != want {
			t.Fatalf("got %q want %q err=%v", got, want, err)
		}
	}
	write("concurrent", dir, `"cli"`, "user", completionPromptEchoMark(newCompletionMarks()), start)
	write("quoted", dir, `"cli"`, "assistant", marker, start)
	write("fork", dir, `{"subagent":{"other":"fork"}}`, "user", marker, start)
	write("other", t.TempDir(), `"cli"`, "user", marker, start)
	write("stale", dir, `"cli"`, "user", marker, start.Add(-time.Hour))
	check("")
	want := write("ours", dir, `"cli"`, "user", "task\n"+marker, start)
	write("newer", dir, `"cli"`, "user", "another worker", start.Add(time.Second))
	check(want)
	write("copy", dir, `"cli"`, "user", marker, start)
	check("")
}

func TestInterruptedTurnCannotSubmitMarkers(t *testing.T) {
	m := newCompletionMarks()
	for _, text := range []string{m.Summary + "\nresult\n" + m.Lessons + "\nnotes\n" + m.End, m.NeedInput + "\nquestion\n" + m.End} {
		for _, first := range []bool{true, false} {
			initial, fault := "working", error(nil)
			if first {
				initial, fault = text, context.Canceled
			}
			n := 0
			_, _, _, _, done, ask, err := driveAgentTurns(initial, fault, m, func(string) (string, error) {
				n++
				return text, context.Canceled
			})
			if done || ask || !errors.Is(err, context.Canceled) || first && n != 0 || !first && n != 1 {
				t.Fatalf("stale turn accepted: done=%t ask=%t err=%v n=%d", done, ask, err, n)
			}
		}
	}
}

func TestPTYWideCharacterRefresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY fixture requires a POSIX shell")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	// The second row starts with stale text. A full-width character must
	// overwrite two terminal cells, even across cursor jumps and split writes.
	s, err := startSession(ctx, t.TempDir(), "sh", "-c", `
stty raw -echo
printf '\033[2J\033[H\033[6n'
dd bs=1 count=6 of=/dev/null 2>/dev/null
printf '[[NBCO_SUMMARY]]\r\nABCDEFGHIJKL ID 15\033[2;1H账\033[2;3H目\033[2;5H已\033[2;7H核\033[2;9H对\033[2;11H。\033[3;1H[[NBCO_END]]'
exec sleep 15
`)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	for !strings.Contains(s.Screen(), "[[NBCO_END]]") {
		select {
		case <-ctx.Done():
			t.Fatalf("cursor reply or redraw stalled: %q", s.Screen())
		case <-time.After(20 * time.Millisecond):
		}
	}
	lines := strings.Split(s.Screen(), "\n")
	if len(lines) < 3 || lines[1] != "账目已核对。 ID 15" {
		t.Fatalf("wide glyphs left stale content %q", lines)
	}
}

func startupFixture(text string) func() (string, int) {
	return func() (string, int) { return text, -1 }
}

func TestCLIStartupAndExitAreNotTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	closed := make(chan struct{})
	close(closed)
	write := func([]byte) error { t.Fatal("unexpected startup input"); return nil }
	if err := warmup(ctx, startupFixture(""), write, closed, "codex"); !errors.Is(err, errCLIClosed) {
		t.Fatal(err)
	}
	o := defaultWaitOpts()
	o.closed = closed
	if screen, err := waitIdle(ctx, o, "", func() string { return "stale" }); screen != "" || !errors.Is(err, errCLIClosed) {
		t.Fatal(screen, err)
	}
	err := warmup(ctx, startupFixture("Choose the text style that looks best with your terminal"), write, nil, "claude")
	if !errors.Is(err, errCLINotReady) {
		t.Fatal(err)
	}
	err = warmup(ctx, startupFixture("Do you trust the files in this folder?\n❯ 1. Yes, I trust this folder\n────\n❯ \n────\n就绪"), write, nil, "claude")
	if err != nil {
		t.Fatal(err)
	}
}

func TestCodexEmbeddedFlagAndSymlinkedHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	home := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", link)
	bin := filepath.Join(home, "codex")
	w := newWorker(Config{Engine: "codex", Bin: bin})
	rt := &EngineRuntime{Model: "chosen-by-hub", BaseURL: "http://127.0.0.1:1/v1"}
	for _, flag := range []string{"--old-option", "--no-daemon"} {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = --help ];then echo '  "+flag+"';else echo fixture;fi\n"), 0700); err != nil {
			t.Fatal(err)
		}
		inv := w.cliInvocationFor(SessionInfo{}, home, rt)
		if slices.Contains(inv.Args, "--no-daemon") != (flag == "--no-daemon") || !slices.Contains(inv.Args, "--model=chosen-by-hub") {
			t.Fatal(inv.Args)
		}
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[tui]\nscreen_reader_detection_done=true\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if w.engineRuntimeFingerprint(home, rt) != inv.RuntimeFingerprint {
			t.Fatal("the first config changed the canonical path")
		}
	}
}

func TestClaudeRuntimeTracksAccountAndToolsNotCounters(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	w := newWorker(Config{Engine: "claude", Bin: filepath.Join(root, "fake")})
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(n int, account, server string) {
		write(".claude.json", fmt.Sprintf(`{"numStartups":%d,"userID":%q,"projects":{"a":{"lastSessionId":%d,"mcpServers":{"demo":%q}}}}`, n, account, n, server))
	}
	fp := func() string { return w.engineRuntimeFingerprint(dir, nil) }
	state(1, "first", "one")
	write("settings.json", `{"theme":"dark","model":"alpha"}`)
	first := fp()
	state(25, "first", "one")
	write("settings.json", `{"model":"alpha","theme":"light"}`)
	if fp() != first {
		t.Fatal("history counters rotated the session")
	}
	state(25, "second", "one")
	if fp() == first {
		t.Fatal("account change ignored")
	}
	state(25, "first", "two")
	if fp() == first {
		t.Fatal("MCP settings ignored")
	}
	state(25, "first", "one")
	write("settings.json", `{"model":"beta"}`)
	if fp() == first {
		t.Fatal("model change ignored")
	}
}

func TestStockComposerRequiresAnInputSurface(t *testing.T) {
	for _, tc := range []struct {
		engine, screen string
		ready          bool
	}{
		{"codex", "─────\n› 请输入问题\n─────\n模型 · 工作目录", true},
		{"claude", "─────\n❯ \n─────\n工作模式", true},
		{"codex", "Loading…", false},
		{"codex", "› 1. Yes, continue\n  2. No", false},
		{"claude", "─────\n❯ 1. 确认\n─────", false},
		{"claude", "❯ earlier message\nWorking…", false},
		{"codex", "›\nOther dialog\n› 2. 返回", false},
	} {
		if stockComposerVisible(tc.screen, tc.engine, -1) != tc.ready {
			t.Errorf("%s %q", tc.engine, tc.screen)
		}
	}
	const borderless = "\n\n› 输入问题\n\n模型和目录\n快捷键"
	if !stockComposerVisible(borderless, "codex", 2) || stockComposerVisible(borderless, "codex", 5) || stockComposerVisible("› 1. Yes, proceed", "codex", 0) {
		t.Fatal("cursor should be on the active input line, never on a menu")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2200*time.Millisecond)
	defer cancel()
	err := warmup(ctx, startupFixture("› 1. Yes, continue\n  2. No"), func([]byte) error { t.Fatal("unrelated prompt acknowledged"); return nil }, nil, "codex")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("static unknown menu accepted: %v", err)
	}
}
