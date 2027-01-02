package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The PTY owns the conversation. Its private transcript is an optional,
// read-only lifecycle signal. No transcript text is returned to the hub.
// Keep this cursor local to a single claimed execution, never to a Worker.
type nativeTurns struct {
	engine, dir, ref, marker string
	started, nextSearch      time.Time
	searchDelay              time.Duration
	path                     string
	file                     os.FileInfo
	offset                   int64
	prompt, turnID           string
	state                    turnState
	assistant                bool
}

type turnState uint8

const (
	turnUnobserved turnState = iota
	turnRunning
	turnFinished
	turnInterrupted
)

var errNativeInterrupted = errors.New("客户端报告本轮中断，或已确认的会话记录发生变化")

func watchNativeTurns(cfg Config, dir, ref, marker string, started time.Time) *nativeTurns {
	if len(cfg.Args) != 0 || (cfg.Engine != "codex" && cfg.Engine != "claude") {
		return nil
	}
	ref = cleanEngineSessionRef(ref)
	if ref == "" && (cfg.Engine != "codex" || marker == "") {
		return nil
	}
	return &nativeTurns{engine: cfg.Engine, dir: canonicalDir(dir), ref: ref, marker: marker, started: started}
}

// Snapshot the end before sending input. A continuation may contain the
// exact same prompt as a previous turn. Old completion lines cannot count.
func (n *nativeTurns) begin(prompt string) {
	if n == nil {
		return
	}
	n.prompt = strings.TrimSpace(prompt)
	n.turnID, n.state, n.assistant = "", turnUnobserved, false
	n.nextSearch, n.searchDelay = time.Time{}, 0
	if n.path == "" && n.ref != "" {
		n.locate()
	}
	if n.path != "" {
		info, err := os.Lstat(n.path)
		if err != nil || !info.Mode().IsRegular() || info.Size() < n.offset || n.file != nil && !os.SameFile(n.file, info) {
			n.state = turnInterrupted
			return
		}
		n.offset, n.file = info.Size(), info
	}
}

func (n *nativeTurns) locate() {
	if time.Now().Before(n.nextSearch) {
		return
	}
	n.searchDelay = min(30*time.Second, max(2*time.Second, 2*n.searchDelay))
	n.nextSearch = time.Now().Add(n.searchDelay)
	if n.engine == "codex" {
		root, err := codexSessionsDir()
		if err != nil {
			return
		}
		meta, err := findCodexSession(root, n.dir, n.started, n.marker, n.ref)
		if err == nil && meta.Path != "" {
			n.path, n.ref = meta.Path, meta.ID
		}
		return
	}
	// Claude receives --session-id or --resume before any input. Do not
	// infer a project slug from the cwd or search other conversations.
	root, _ := claudeConfigPaths()
	projects := filepath.Join(root, "projects")
	dirs, _ := os.ReadDir(projects)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		p := filepath.Join(projects, d.Name(), n.ref+".jsonl")
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if n.path != "" {
			n.path = ""
			return
		}
		n.path = p
	}
}

// Read complete appended records only, bounded per poll. A missing log
// before the first matching input means the CLI needs the PTY adapter.
func (n *nativeTurns) poll() (turnState, bool) {
	if n == nil || n.prompt == "" {
		return turnUnobserved, false
	}
	if n.state == turnInterrupted {
		return n.state, false
	}
	if n.path == "" {
		n.locate()
		if n.path == "" {
			return n.state, false
		}
	}
	info, err := os.Lstat(n.path)
	if err != nil || !info.Mode().IsRegular() || n.file != nil && !os.SameFile(n.file, info) || info.Size() < n.offset {
		return n.lost()
	}
	if info.Size() == n.offset {
		return n.state, false
	}
	f, err := os.Open(n.path)
	if err != nil {
		return n.lost()
	}
	defer f.Close()
	n.file, err = f.Stat()
	if err != nil || !os.SameFile(info, n.file) {
		return n.lost()
	}
	const batch = 4 << 20
	reader := bufio.NewReader(io.NewSectionReader(f, n.offset, batch))
	start := n.offset
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) == batch {
				return n.lost()
			}
			break // leave a partial last line for the next poll
		}
		if err != nil {
			return n.lost()
		}
		n.offset += int64(len(line))
		if n.engine == "codex" {
			n.codexEvent(line)
		} else {
			n.claudeEvent(line)
		}
		if n.state == turnInterrupted {
			break
		}
	}
	return n.state, n.offset != start
}

func (n *nativeTurns) lost() (turnState, bool) {
	if n.state != turnUnobserved {
		n.state = turnInterrupted
	}
	return n.state, false
}

func (n *nativeTurns) codexEvent(line []byte) {
	var event struct {
		Type    string `json:"type"`
		Payload struct {
			Type   string `json:"type"`
			TurnID string `json:"turn_id"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	p := event.Payload
	if event.Type == "event_msg" && p.Type == "task_started" && p.TurnID != "" {
		if n.state != turnUnobserved && p.TurnID != n.turnID {
			n.state = turnInterrupted
			return
		}
		n.turnID = p.TurnID
		return
	}
	if n.turnID == "" {
		return
	}
	if n.state == turnUnobserved && strings.TrimSpace(codexInputText(line)) == n.prompt {
		n.state = turnRunning
	}
	if n.state != turnRunning || event.Type != "event_msg" || p.TurnID != n.turnID {
		return
	}
	switch p.Type {
	case "task_complete":
		n.state = turnFinished
	case "turn_aborted", "task_failed":
		n.state = turnInterrupted
	}
}

func (n *nativeTurns) claudeEvent(line []byte) {
	var event struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"sessionId"`
		CWD       string `json:"cwd"`
		Sidechain bool   `json:"isSidechain"`
		APIError  bool   `json:"isApiErrorMessage"`
		Message   struct {
			Role    string          `json:"role"`
			Stop    string          `json:"stop_reason"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &event) != nil || event.Sidechain || event.SessionID != n.ref || event.CWD == "" || canonicalDir(event.CWD) != n.dir {
		return
	}
	msg := event.Message
	if event.Type == "user" && msg.Role == "user" {
		var text string
		if json.Unmarshal(msg.Content, &text) != nil {
			var parts []struct{ Type, Text string }
			if json.Unmarshal(msg.Content, &parts) != nil || len(parts) != 1 || parts[0].Type != "text" {
				return // a tool result is also sent in the user role
			}
			text = parts[0].Text
		}
		if n.state == turnUnobserved && strings.TrimSpace(text) == n.prompt {
			n.state = turnRunning
		} else if n.state != turnUnobserved {
			n.state = turnInterrupted
		}
		return
	}
	if n.state != turnRunning {
		return
	}
	if event.Type == "assistant" && msg.Role == "assistant" {
		n.assistant = msg.Stop != "tool_use"
		switch {
		case event.APIError || msg.Stop == "max_tokens" || msg.Stop == "refusal":
			n.state = turnInterrupted
		case msg.Stop == "end_turn" || msg.Stop == "stop_sequence":
			n.state = turnFinished
		}
	}
	if event.Type == "system" && event.Subtype == "turn_duration" && n.assistant {
		n.state = turnFinished
	}
}
