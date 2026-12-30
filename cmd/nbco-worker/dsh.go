package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

var errDSHPermission = errors.New("DSH 请求额外授权，操作已取消")

// One interactive ACP connection per claim. The native session can survive
// it, but no process, tool event or outstanding approval is shared by runs.
type dshSession struct {
	cmd          *exec.Cmd
	in           io.WriteCloser
	conn         *acp.Connection
	stop         context.CancelFunc
	stopOnCancel func() bool
	cancelDone   chan struct{}
	once         sync.Once
	caps         acp.SessionCapabilities

	mu         sync.Mutex
	id         acp.SessionId
	receiving  bool
	cancelTurn context.CancelFunc
	permission bool
	reply      strings.Builder
	status     map[acp.ToolCallId]acp.ToolCallStatus
}

// Only the ACP protocol stream is read. Credentials, diagnostics and reasoning
// are never copied into progress, the completion parser or the reviewer.
func startDSH(ctx context.Context, bin, dir string) (*dshSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	procCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(procCtx, bin, "acp")
	cmd.Dir = dir
	configureProcessTree(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		in.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		stop()
		return nil, fmt.Errorf("启动 DSH ACP 失败: %w", err)
	}
	s := &dshSession{cmd: cmd, in: in, stop: stop, cancelDone: make(chan struct{})}
	s.conn = acp.NewConnection(s.handle, in, out)
	s.conn.SetLogger(slog.New(slog.DiscardHandler))
	s.stopOnCancel = context.AfterFunc(ctx, func() {
		// Give the agent a chance to stop its tools. A stuck pipe must
		// never prevent cancellation of the entire process group.
		defer close(s.cancelDone)
		defer stop()
		timer := time.AfterFunc(300*time.Millisecond, stop)
		defer timer.Stop()
		s.mu.Lock()
		id := s.id
		s.mu.Unlock()
		if id != "" {
			_ = s.conn.SendNotification(context.Background(), acp.AgentMethodSessionCancel, acp.CancelNotification{SessionId: id})
			select {
			case <-s.conn.Done():
			case <-procCtx.Done():
			}
		}
	})
	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	init, err := acp.SendRequest[acp.InitializeResponse](s.conn, initCtx, acp.AgentMethodInitialize, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "nbco-worker", Version: workerVersion()},
	})
	if err != nil || init.ProtocolVersion != acp.ProtocolVersionNumber {
		s.Kill()
		return nil, errors.New("DSH ACP 握手失败，请检查本机 dsh acp 支持和运行配置")
	}
	s.caps = init.AgentCapabilities.SessionCapabilities
	return s, nil
}

func (s *dshSession) open(ctx context.Context, dir, resume, model string) (string, error) {
	cwd, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	openCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ref := cleanEngineSessionRef(resume)
	var options []acp.SessionConfigOption
	if ref != "" && s.caps.Resume != nil {
		resumed, err := acp.SendRequest[acp.ResumeSessionResponse](s.conn, openCtx, acp.AgentMethodSessionResume, acp.ResumeSessionRequest{
			SessionId: acp.SessionId(ref), Cwd: cwd, McpServers: []acp.McpServer{},
		})
		if err != nil {
			return "", errors.New("DSH 无法恢复原会话，未发送任务，请核对本机账号和会话状态")
		}
		options = resumed.ConfigOptions
	} else {
		newSession, err := acp.SendRequest[acp.NewSessionResponse](s.conn, openCtx, acp.AgentMethodSessionNew, acp.NewSessionRequest{
			Cwd: cwd, McpServers: []acp.McpServer{},
		})
		if err != nil || strings.TrimSpace(string(newSession.SessionId)) == "" {
			return "", errors.New("DSH 会话创建失败，请核对本机登录和工作目录")
		}
		ref = string(newSession.SessionId)
		options = newSession.ConfigOptions
	}
	s.mu.Lock()
	s.id = acp.SessionId(ref)
	s.mu.Unlock()
	if wanted := strings.TrimSpace(model); wanted != "" {
		if err := s.selectModel(openCtx, options, wanted); err != nil {
			return "", err
		}
	}
	// Opaque ACP IDs work in-process. Only UUIDs can cross the existing
	// Worker resume boundary, with the same directory and runtime checks.
	return cleanEngineSessionRef(ref), nil
}

// DSH publishes model values as [provider ID, model ID] JSON. Match the
// operator's exact IDs and send the original ACP value, never a display name.
func (s *dshSession) selectModel(ctx context.Context, options []acp.SessionConfigOption, wanted string) error {
	for _, option := range options {
		o := option.Select
		if o == nil || o.Category == nil || *o.Category != acp.SessionConfigOptionCategoryModel {
			continue
		}
		var choices []acp.SessionConfigSelectOption
		if groups := o.Options.Grouped; groups != nil {
			for _, g := range *groups {
				choices = append(choices, g.Options...)
			}
		} else if list := o.Options.Ungrouped; list != nil {
			choices = *list
		}
		for _, choice := range choices {
			var pair []string
			if json.Unmarshal([]byte(choice.Value), &pair) != nil || len(pair) != 2 || pair[0]+"/"+pair[1] != wanted {
				continue
			}
			if o.CurrentValue == choice.Value {
				return nil
			}
			result, err := acp.SendRequest[acp.SetSessionConfigOptionResponse](s.conn, ctx, acp.AgentMethodSessionSetConfigOption, acp.SetSessionConfigOptionValueId{
				SessionId: s.id, ConfigId: o.Id, Value: choice.Value,
			})
			if err == nil {
				for _, current := range result.ConfigOptions {
					if item := current.Select; item != nil && item.Id == o.Id && item.CurrentValue == choice.Value {
						return nil
					}
				}
			}
			return errors.New("DSH 未确认所选模型，未发送任务")
		}
	}
	return errors.New("DSH 的 ACP 配置中找不到指定的 dsh_model，请核对提供商 ID 和模型 ID")
}

func (s *dshSession) handle(_ context.Context, method string, raw json.RawMessage) (any, *acp.RequestError) {
	switch method {
	case acp.ClientMethodSessionRequestPermission:
		var req struct {
			ID acp.SessionId `json:"sessionId"`
		}
		if json.Unmarshal(raw, &req) == nil {
			s.mu.Lock()
			if s.receiving && req.ID == s.id {
				s.permission = true
				s.cancelTurn()
			}
			s.mu.Unlock()
		}
		return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{Outcome: "cancelled"}}}, nil
	case acp.ClientMethodSessionUpdate:
		var n acp.SessionNotification
		if json.Unmarshal(raw, &n) != nil {
			return nil, nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.receiving || s.id != n.SessionId || s.permission {
			return nil, nil
		}
		u := n.Update
		switch {
		case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
			s.reply.WriteString(u.AgentMessageChunk.Content.Text.Text)
			if s.reply.Len() > 128<<10 {
				tail := clipTail(s.reply.String(), 64<<10)
				s.reply.Reset()
				s.reply.WriteString(tail)
			}
		case u.ToolCall != nil:
			s.recordTool(u.ToolCall.ToolCallId, u.ToolCall.Status)
		case u.ToolCallUpdate != nil:
			if status, ok := u.ToolCallUpdate.Status.Value(); ok {
				s.recordTool(u.ToolCallUpdate.ToolCallId, status)
			}
		}
		return nil, nil
	default:
		// The client does not advertise filesystem or terminal capabilities.
		return nil, acp.NewMethodNotFound(method)
	}
}

func (s *dshSession) recordTool(id acp.ToolCallId, status acp.ToolCallStatus) {
	if _, exists := s.status[id]; (exists || len(s.status) < 2048) && len(id) <= 256 && id != "" {
		s.status[id] = status
	}
}

func (s *dshSession) Screen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.progress()
}

func (s *dshSession) progress() string {
	var done, failed int
	for _, v := range s.status {
		switch v {
		case acp.ToolCallStatusCompleted:
			done++
		case acp.ToolCallStatusFailed:
			failed++
		}
	}
	return fmt.Sprintf("DSH 本轮工具调用 %d 次，完成 %d 次，失败 %d 次。", len(s.status), done, failed)
}

func (s *dshSession) submitAndWait(ctx context.Context, text string, _ waitOpts) (string, error) {
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if s.permission {
		s.mu.Unlock()
		return "", errDSHPermission
	}
	id := s.id
	s.cancelTurn = cancel
	s.receiving = true
	s.reply.Reset()
	s.status = make(map[acp.ToolCallId]acp.ToolCallStatus)
	s.mu.Unlock()
	result, err := acp.SendRequest[acp.PromptResponse](s.conn, turnCtx, acp.AgentMethodSessionPrompt, acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receiving = false
	s.cancelTurn = nil
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if s.permission {
		return "", errDSHPermission
	}
	if err != nil {
		return "", errors.New("DSH 对话中断，请检查本地模型、登录及 ACP 服务状态")
	}
	if result.StopReason != acp.StopReasonEndTurn {
		return "", errors.New("DSH 本轮未正常结束，不能确认交付")
	}
	return s.progress() + "\n" + s.reply.String(), nil
}

func (s *dshSession) Kill() {
	s.once.Do(func() {
		timer := time.AfterFunc(1500*time.Millisecond, s.stop)
		defer timer.Stop()
		defer s.stop()
		if !s.stopOnCancel() {
			<-s.cancelDone
		} else if s.id != "" {
			if s.permission {
				_ = s.conn.SendNotification(context.Background(), acp.AgentMethodSessionCancel, acp.CancelNotification{SessionId: s.id})
			}
			if s.caps.Close != nil {
				closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
				_, _ = acp.SendRequest[acp.CloseSessionResponse](s.conn, closeCtx, acp.AgentMethodSessionClose, acp.CloseSessionRequest{SessionId: s.id})
				cancel()
			}
		}
		_ = s.in.Close()
		_ = s.cmd.Wait()
	})
}
