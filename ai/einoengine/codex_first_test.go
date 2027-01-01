package einoengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/ihtml/agent"
	"github.com/zdypro888/ihtml/agent/codex"
)

func TestCodexQuotaWindows(t *testing.T) {
	now := time.Now().Unix()
	week := codex.Window{WindowDurationMins: 10080, UsedPercent: 100, ResetsAt: now + 86400}
	short := codex.Window{WindowDurationMins: 300, UsedPercent: 100, ResetsAt: now + 60}
	checks := 0
	windows := []codex.Window{short, week}
	p := &codexPreference{limits: func(context.Context) ([]codex.Window, error) {
		checks++
		return windows, nil
	}}
	if !p.exhausted(t.Context()) || p.recheckAt.Load() <= short.ResetsAt || p.recheckAt.Load() > time.Now().Unix()+300 {
		t.Fatalf("multi-window retry=%d checks=%d", p.recheckAt.Load(), checks)
	}
	if !p.exhausted(t.Context()) || checks != 1 {
		t.Fatal("exhausted window was not cached")
	}
	p.recheckAt.Store(now - 1)
	windows = []codex.Window{{UsedPercent: 99, WindowDurationMins: 300}, {UsedPercent: 100, WindowDurationMins: 60, ResetsAt: now - 1}}
	if p.exhausted(t.Context()) || checks != 2 {
		t.Fatal("failed to recover automatically")
	}
	windows = []codex.Window{windows[0], short}
	if !p.exhausted(t.Context()) || p.recheckAt.Load() != short.ResetsAt {
		t.Fatal("secondary limit ignored")
	}
	p.recheckAt.Store(0)
	windows = []codex.Window{{UsedPercent: 100, WindowDurationMins: 60}}
	if !p.exhausted(t.Context()) || p.recheckAt.Load() > time.Now().Unix()+30 {
		t.Fatal("missing reset needs short recheck")
	}
	for _, w := range [][]codex.Window{nil, {{UsedPercent: 100}}, {{UsedPercent: 101, WindowDurationMins: 30}}} {
		p.recheckAt.Store(0)
		windows = w
		if p.exhausted(t.Context()) {
			t.Fatalf("invalid window triggered paid fallback: %+v", w)
		}
	}
}

func TestCodexPinsSessionsAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		user          int64
		edit          func(*agent.TurnRequest)
		want          string
	}{
		{"owner", "", 7, nil, "codex"},
		{"different user", "", 9, nil, "api"},
		{"no interactive identity", "", 0, nil, "api"},
		{"model override", "", 7, func(r *agent.TurnRequest) { r.Model = "other" }, "api"},
		{"hard token budget", "", 7, func(r *agent.TurnRequest) { r.MaxOutputTokens = 128 }, "api"},
		{"internal", "", 7, func(r *agent.TurnRequest) { r.Mode = agent.TurnModeOneShot }, "api"},
		{"existing api", "eino:chat:turn:10:scope", 7, nil, "api"},
		{"existing codex", "eino:codex:7:turn:10:scope", 7, nil, "codex"},
		{"changed owner", "eino:codex:7:turn:10:scope", 8, nil, "error"},
		{"prefix confusion", "eino:codex:70:turn:10:scope", 7, nil, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			runner := func(name string) runTurn {
				return func(context.Context, *agent.TurnRequest) (*agent.TurnResult, error) {
					calls++
					return &agent.TurnResult{Text: name}, nil
				}
			}
			p := &codexPreference{userID: 7, namespace: "eino:codex:7", model: "test", primary: runner("codex"),
				limits: func(context.Context) ([]codex.Window, error) {
					if tc.want != "codex" || tc.session != "" {
						t.Fatal("queried another account's quota or re-routed a checkpoint")
					}
					return nil, errors.New("meter offline")
				}}
			r := &agent.TurnRequest{Mode: agent.TurnModeDeep, EngineSession: tc.session}
			if tc.session != "" {
				r.Resume = &agent.ResumeRequest{CheckPointID: "pending"}
			}
			if tc.edit != nil {
				tc.edit(r)
			}
			out, _, err := p.run(t.Context(), tc.user, r, runner("api"))
			if tc.want == "error" {
				if err == nil || calls != 0 {
					t.Fatal("cross-principal resume accepted")
				}
			} else if err != nil || calls != 1 || out.Text != tc.want {
				t.Fatalf("got %v err=%v calls=%d", out, err, calls)
			}
		})
	}
}

func TestCodexMidTurnExhaustion(t *testing.T) {
	for _, scenario := range []string{"clean", "handler", "delta", "event", "partial", "approval", "canceled", "timeout", "login", "isolation", "unknown", "fake quota text", "cancel during check"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var paid, checks, written, streamed int
			r := &agent.TurnRequest{Mode: agent.TurnModeDeep, InvocationScope: "turn:5", UserText: "hello",
				OnDelta: func(string) { streamed++ },
				Tools: []agent.Tool{{Handler: func(context.Context, json.RawMessage) (string, error) {
					written++
					return "submitted", errors.New("status uncertain")
				}}}}
			p := &codexPreference{userID: 7, limits: func(context.Context) ([]codex.Window, error) {
				checks++
				if checks == 1 || scenario == "fake quota text" {
					return nil, nil
				}
				if scenario == "unknown" {
					return nil, errors.New("offline")
				}
				if scenario == "cancel during check" {
					cancel()
				}
				return []codex.Window{{UsedPercent: 100, WindowDurationMins: 60}}, nil
			}, primary: func(ctx context.Context, r *agent.TurnRequest) (*agent.TurnResult, error) {
				switch scenario {
				case "handler":
					_, _ = r.Tools[0].Handler(ctx, nil)
				case "delta":
					r.OnDelta("start")
				case "event":
					r.OnEvent(agent.Step{Kind: agent.StepToolCall})
				case "partial":
					return &agent.TurnResult{FinishReason: "agent_error"}, errors.New("failed")
				case "approval":
					return &agent.TurnResult{PendingApproval: &agent.PendingApproval{}}, nil
				case "canceled":
					cancel()
				case "timeout":
					return nil, context.DeadlineExceeded
				case "login":
					return nil, fmt.Errorf("wrapped: %w", codex.ErrLogin)
				case "isolation":
					return nil, codex.ErrIsolation
				}
				return nil, errors.New("quota 429 usage limit reached")
			}}
			_, route, err := p.run(ctx, 7, r, func(_ context.Context, in *agent.TurnRequest) (*agent.TurnResult, error) {
				paid++
				if in != r || in.InvocationScope != "turn:5" || in.UserText != "hello" {
					t.Fatal("lost original request")
				}
				return &agent.TurnResult{Text: "ok"}, nil
			})
			if scenario == "clean" {
				if err != nil || paid != 1 || route != "api_quota_retry" || checks != 2 {
					t.Fatalf("fallback: %v %v %v %v", err, paid, route, checks)
				}
			} else if paid != 0 || scenario == "handler" && written != 1 || scenario == "delta" && streamed != 1 {
				t.Fatalf("unsafe retry or lost progress: api=%d writes=%d deltas=%d", paid, written, streamed)
			}
		})
	}
}

func TestCodexConcurrentRequestsDoNotSharePrincipal(t *testing.T) {
	var codexCalls, apiCalls atomic.Int32
	p := &codexPreference{userID: 1, limits: func(context.Context) ([]codex.Window, error) { return nil, nil },
		primary: func(_ context.Context, r *agent.TurnRequest) (*agent.TurnResult, error) {
			if !strings.HasPrefix(r.UserText, "private") {
				t.Error("another user sent to codex")
			}
			codexCalls.Add(1)
			return &agent.TurnResult{}, nil
		}}
	api := func(_ context.Context, r *agent.TurnRequest) (*agent.TurnResult, error) {
		if !strings.HasPrefix(r.UserText, "other") {
			t.Error("private request sent to API")
		}
		apiCalls.Add(1)
		return &agent.TurnResult{}, nil
	}
	done := make(chan struct{}, 40)
	for i := range 40 {
		go func() {
			id := int64(1 + i%2)
			_, _, err := p.run(t.Context(), id, &agent.TurnRequest{Mode: agent.TurnModeDeep, UserText: []string{"private", "other"}[i%2]}, api)
			if err != nil {
				t.Error(err)
			}
			done <- struct{}{}
		}()
	}
	for range 40 {
		<-done
	}
	if codexCalls.Load() != 20 || apiCalls.Load() != 20 {
		t.Fatal("routing crossed requests")
	}
}

func TestCodexLateHandlerCannotRaceAPIRetry(t *testing.T) {
	for range 100 {
		var calls atomic.Int32
		req, closeIfIdle := observeAttempt(&agent.TurnRequest{
			Tools: []agent.Tool{{Handler: func(context.Context, json.RawMessage) (string, error) {
				calls.Add(1)
				return "done", nil
			}}},
		})
		done := make(chan error, 1)
		go func() {
			_, err := req.Tools[0].Handler(t.Context(), nil)
			done <- err
		}()
		retry := closeIfIdle()
		err := <-done
		if retry {
			if calls.Load() != 0 || !errors.Is(err, context.Canceled) {
				t.Fatal("late mutation following fallback")
			}
		} else if calls.Load() != 1 || err != nil {
			t.Fatal("winning request was lost")
		}
	}
}
