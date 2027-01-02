package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func appendCLIRecord(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line); err != nil {
		t.Error(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCodexTurnEventsRespectIdentityAndRepeatedInput(t *testing.T) {
	root, dir, ref := t.TempDir(), t.TempDir(), uuid.NewString()
	t.Setenv("CODEX_HOME", root)
	path := filepath.Join(root, "sessions", "rollout-"+ref+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	marker := completionPromptEchoMark(newCompletionMarks())
	prompt := "一段提问\n" + marker
	start := time.Now()
	n := watchNativeTurns(Config{Engine: "codex"}, dir, "", marker, start)
	n.begin(prompt)
	appendCLIRecord(t, path, fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"cli"}}`+"\n", ref, dir))
	input := fmt.Sprintf(`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", prompt)
	event := func(kind, id string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", kind, id)
	}
	appendCLIRecord(t, path, event("task_started", "a")+input+event("task_complete", "other"))
	check := func(want turnState) {
		t.Helper()
		if got, _ := n.poll(); got != want {
			t.Fatalf("got %d want %d", got, want)
		}
	}
	check(turnRunning)
	if n.ref != ref {
		t.Fatal("did not find the nonce-bound session")
	}
	done := event("task_complete", "a")
	appendCLIRecord(t, path, done[:len(done)-2])
	check(turnRunning)
	appendCLIRecord(t, path, done[len(done)-2:])
	check(turnFinished)
	n = watchNativeTurns(Config{Engine: "codex"}, dir, ref, marker, start.Add(time.Hour))
	n.begin(prompt)
	check(turnUnobserved)
	appendCLIRecord(t, path, event("task_started", "quoted")+strings.Replace(input, "一段提问", "曾提到一段提问", 1)+event("task_complete", "quoted"))
	check(turnUnobserved)
	appendCLIRecord(t, path, event("task_started", "b")+input+event("task_complete", "a"))
	check(turnRunning)
	appendCLIRecord(t, path, event("turn_aborted", "b"))
	check(turnInterrupted)
	_, err := waitIdle(t.Context(), waitOpts{native: n, Poll: time.Millisecond}, "", func() string { return "stale answer" })
	if !errors.Is(err, errNativeInterrupted) {
		t.Fatal(err)
	}
}

func TestClaudeTurnEventsIgnoreOtherSessionsToolsAndTruncation(t *testing.T) {
	root, dir, ref := t.TempDir(), t.TempDir(), uuid.NewString()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "unrelated-project-slug", ref+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(id, cwd, role, stop string, side bool) {
		appendCLIRecord(t, path, fmt.Sprintf(`{"type":%q,"sessionId":%q,"cwd":%q,"isSidechain":%t,"message":{"role":%q,"content":"go","stop_reason":%q}}`+"\n", role, id, cwd, side, role, stop))
	}
	write(ref, dir, "user", "", false)
	write(ref, dir, "assistant", "end_turn", false)
	n := watchNativeTurns(Config{Engine: "claude"}, dir, ref, "", time.Now())
	n.begin("go")
	check := func(want turnState) {
		t.Helper()
		if got, _ := n.poll(); got != want {
			t.Fatalf("got %d want %d", got, want)
		}
	}
	write(ref, dir, "user", "", true)
	write(ref, t.TempDir(), "user", "", false)
	write(uuid.NewString(), dir, "user", "", false)
	check(turnUnobserved)
	write(ref, dir, "user", "", false)
	write(ref, dir, "assistant", "tool_use", false)
	write(ref, dir, "assistant", "end_turn", true)
	write(uuid.NewString(), dir, "assistant", "end_turn", false)
	check(turnRunning)
	write(ref, dir, "assistant", "end_turn", false)
	check(turnFinished)
	n.begin("go")
	appendCLIRecord(t, path, fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"message":{"role":"user","content":[{"type":"tool_result","text":"go"}]}}`+"\n", ref, dir))
	check(turnUnobserved)
	appendCLIRecord(t, path, fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"message":{"role":"user","content":[{"type":"text","text":"go"}]}}`+"\n", ref, dir))
	check(turnRunning)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	check(turnInterrupted)
}

func TestNativeLifecycleOutranksBusyAndQuietText(t *testing.T) {
	root, dir, ref := t.TempDir(), t.TempDir(), uuid.NewString()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "fixture", ref+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	appendCLIRecord(t, path, "")
	n := watchNativeTurns(Config{Engine: "claude"}, dir, ref, "", time.Now())
	n.begin("start")
	appendCLIRecord(t, path, fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"message":{"role":"user","content":"start"}}`+"\n", ref, dir))
	o := waitOpts{native: n, Poll: time.Millisecond, Stable: 3 * time.Millisecond, Busy: busyRe, BusyStable: 4 * time.Millisecond, BusyStuck: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := waitIdle(ctx, o, "", func() string { return "正在运算…" }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("active turn declared idle: %v", err)
	}
	appendCLIRecord(t, path, fmt.Sprintf(`{"type":"assistant","sessionId":%q,"cwd":%q,"message":{"role":"assistant","stop_reason":"end_turn"}}`+"\n", ref, dir))
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	if _, err := waitIdle(ctx2, o, "", func() string { return "quoted esc to interrupt" }); err != nil {
		t.Fatalf("native completion ignored: %v", err)
	}
	for _, cfg := range []Config{{Engine: "claude", Args: []string{"custom"}}, {Engine: "codex", Args: []string{"custom"}}, {Engine: "dsh"}} {
		if watchNativeTurns(cfg, dir, ref, "", time.Now()) != nil {
			t.Fatalf("unexpected observation for %s", cfg.Engine)
		}
	}
}
