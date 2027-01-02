package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/zdypro888/nbco/workerproto"
)

// An engine reports one turn at a time. It cannot submit a result or grant
// permission. The Worker owns both the claim and the independent review.
type interactiveSession interface {
	submitAndWait(context.Context, string, waitOpts) (string, error)
	Screen() string
	Kill()
}

func (w *Worker) startInteractive(ctx context.Context, task *Run, dir string, rt *EngineRuntime) (interactiveSession, time.Time, error) {
	started := time.Now()
	if w.cfg.Engine == workerproto.EngineDSH {
		s, err := startDSH(ctx, w.cfg.Bin, dir)
		if err != nil {
			return nil, started, err
		}
		// DSH creates its profile on first launch. Fingerprint after that,
		// before creating any task data or attempting a resume.
		inv := w.cliInvocationFor(task.Session, dir, nil)
		task.Session.EngineRuntimeFingerprint = inv.RuntimeFingerprint
		task.Session.EngineSessionRef = inv.ResumeRef
		ref, err := s.open(ctx, dir, inv.ResumeRef, w.cfg.DSHModel)
		if err != nil {
			s.Kill()
			return nil, started, err
		}
		task.Session.EngineSessionRef = ref
		return s, started, nil
	}

	inv := w.cliInvocationFor(task.Session, dir, rt)
	task.Session.EngineRuntimeFingerprint = inv.RuntimeFingerprint
	for {
		task.Session.EngineSessionRef = inv.ResumeRef
		freshRef := ""
		if w.cfg.Engine == "claude" && len(w.cfg.Args) == 0 && inv.ResumeRef == "" {
			// Allocate a private ID. Looking for the most recently touched
			// Claude log could adopt a parallel user's conversation.
			id, err := uuid.NewRandom()
			if err != nil {
				return nil, started, err
			}
			freshRef = id.String()
			inv.Args = append(inv.Args, "--session-id", freshRef)
		}
		if err := ctx.Err(); err != nil {
			return nil, started, err
		}
		started = time.Now()
		s, err := startSessionWithEnv(ctx, dir, w.cfg.Bin, inv.Env, inv.Args...)
		if err != nil {
			return nil, started, fmt.Errorf("启动 %s 失败: %w", w.cfg.Engine, err)
		}
		stock := w.cfg.Engine
		if len(w.cfg.Args) > 0 || stock != "claude" && stock != "codex" {
			stock = ""
		}
		readyErr := warmup(ctx, s.startupScreen, s.Write, s.done, stock)
		if readyErr == nil && s.Alive() && ctx.Err() == nil {
			if freshRef != "" {
				// The CLI can materialize its local identity, project and
				// settings on first launch. Record what this new session uses.
				task.Session.EngineRuntimeFingerprint = w.engineRuntimeFingerprint(dir, rt)
				task.Session.EngineSessionRef = freshRef
			}
			return s, started, nil
		}
		s.Kill()
		if ctx.Err() != nil {
			return nil, started, ctx.Err()
		}
		if readyErr != nil && readyErr != errCLIClosed {
			return nil, started, readyErr
		}
		if inv.ResumeRef == "" {
			return nil, started, fmt.Errorf("%s 在接收任务前退出，请检查工作机登录和配置", w.cfg.Engine)
		}
		// No task text has been sent. A failed resume can be replaced here,
		// but a disconnected turn must not be replayed automatically.
		log.Printf("工作机会话 #%d 恢复失败，改用新交互会话", task.Session.ID)
		inv = w.cliInvocationFor(SessionInfo{}, dir, rt)
		task.Session.EngineRuntimeFingerprint = inv.RuntimeFingerprint
	}
}
