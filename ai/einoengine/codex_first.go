package einoengine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zdypro888/ihtml/agent"
	"github.com/zdypro888/ihtml/agent/codex"
	shared "github.com/zdypro888/ihtml/agent/eino"
	"github.com/zdypro888/nbco/config"
)

const codexNamespace = "eino:codex:"

type runTurn func(context.Context, *agent.TurnRequest) (*agent.TurnResult, error)

type codexPreference struct {
	userID    int64
	model     string
	namespace string
	primary   runTurn
	limits    func(context.Context) ([]codex.Window, error)
	recheckAt atomic.Int64
}

// The two engines share the host's tool/approval semantics and store. They
// have distinct namespaces. No API credentials enter the CLI configuration.
func newCodexPreference(ctx context.Context, pref config.CodexFirstConfig, cfg shared.Config, opts ...Option) (*codexPreference, error) {
	cfg.SessionNamespace = codexNamespace + strconv.FormatInt(pref.UserID, 10)
	cfg.Provider, cfg.CodexBinary = shared.ProviderCodex, pref.Binary
	runtime, err := shared.New(ctx, cfg, opts...)
	if err != nil {
		return nil, err
	}
	return &codexPreference{
		userID: pref.UserID, model: strings.TrimSpace(cfg.Model), namespace: cfg.SessionNamespace,
		primary: runtime.RunTurn, limits: codex.Engine{Binary: pref.Binary}.RateLimits,
	}, nil
}

// Check both Codex windows. Only cache exhaustion, up to the reset or a
// short recheck so purchased credits and account changes are picked up.
// An unavailable meter is not evidence that the user needs paid API calls.
func (p *codexPreference) exhausted(ctx context.Context) bool {
	if time.Now().Unix() < p.recheckAt.Load() {
		return true
	}
	windows, err := p.limits(ctx)
	if err != nil {
		return false
	}
	now := time.Now().Unix()
	var next int64
	for _, w := range windows {
		if w.UsedPercent != 100 || w.WindowDurationMins <= 0 {
			continue
		}
		switch {
		case w.ResetsAt == 0:
			next = max(next, now+30)
		case w.ResetsAt > now:
			next = max(next, min(w.ResetsAt, now+300))
		}
	}
	if next == 0 {
		return false
	}
	p.recheckAt.Store(next)
	slog.Info("Codex 额度已用完，新对话暂用 API", "recheck_at", time.Unix(next, 0).UTC())
	return true
}

func (p *codexPreference) run(ctx context.Context, userID int64, req *agent.TurnRequest, api runTurn) (*agent.TurnResult, string, error) {
	call := func(f runTurn, route string) (*agent.TurnResult, string, error) {
		if err := ctx.Err(); err != nil {
			return nil, route, err
		}
		res, err := f(ctx, req)
		return res, route, err
	}

	// An approval belongs to its original engine even across a restart,
	// quota reset or configuration change. Eino verifies the full binding.
	if strings.HasPrefix(req.EngineSession, codexNamespace) {
		if p == nil || userID != p.userID || !strings.HasPrefix(req.EngineSession, p.namespace+":") {
			return nil, "", errors.New("原 Codex 会话的账号绑定不可用，不能跨通道恢复")
		}
		return call(p.primary, "codex")
	}
	if p == nil || userID != p.userID || req.Resume != nil || req.EngineSession != "" ||
		req.MaxOutputTokens != 0 || (req.Mode != "" && req.Mode != agent.TurnModeDeep) {
		return call(api, "")
	}
	if req.Model != "" && req.Model != p.model {
		return call(api, "api_model_override")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if p.exhausted(ctx) {
		return call(api, "api_quota")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	// A different client may spend the last credit between check and call.
	// iHTML intentionally redacts provider errors. Re-read the meter instead
	// of matching error text, and never restart an observable execution.
	attempt, closeIfIdle := observeAttempt(req)
	res, err := p.primary(ctx, attempt)
	if err == nil || res != nil || !closeIfIdle() || ctx.Err() != nil {
		return res, "codex", err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, codex.ErrLogin) || errors.Is(err, codex.ErrIsolation) || errors.Is(err, codex.ErrNotInstalled) {
		return nil, "codex", err
	}
	if !p.exhausted(ctx) {
		return res, "codex", err
	}
	return call(api, "api_quota_retry")
}

// The handler can commit before Eino reports its event. Mark that boundary
// on entry. A late callback and an API retry must never both win.
func observeAttempt(req *agent.TurnRequest) (*agent.TurnRequest, func() bool) {
	const (
		idle uint32 = iota
		active
		closed
	)
	var state atomic.Uint32
	begin := func() bool {
		return state.CompareAndSwap(idle, active) || state.Load() == active
	}
	r := *req
	r.OnEvent = func(step agent.Step) {
		if begin() && req.OnEvent != nil {
			req.OnEvent(step)
		}
	}
	if req.OnDelta != nil {
		r.OnDelta = func(text string) {
			if begin() {
				req.OnDelta(text)
			}
		}
	}
	r.Tools = slices.Clone(req.Tools)
	for i, t := range r.Tools {
		if t.Handler != nil {
			r.Tools[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
				if !begin() {
					return "", context.Canceled
				}
				return t.Handler(ctx, args)
			}
		}
	}
	return &r, func() bool { return state.CompareAndSwap(idle, closed) }
}
