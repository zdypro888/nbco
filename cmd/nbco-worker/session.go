package main

// PTY 会话层：把 claude/codex 的交互式 TUI 跑在本进程的伪终端下，
// 原生会话事件优先判断轮次状态。缺少信号时读取支持宽字符的终端仿真器。
// 手法来自用户已验证的 github.com/zdypro888/aibridge（agent + bridge/driver）。

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"charm.land/cvt"
	"github.com/creack/pty"
)

const (
	termCols                = 160
	termRows                = 48
	maxStartupPromptAnswers = 4

	// submitEnterDelay：prompt 写入与回车之间的停顿。TUI 对突发输入有 paste
	// 防抖——连着回车一次性写入会被整体当成粘贴缓冲住，永远不会提交；
	// 停顿后单独发 \r 才被当成真实按键。
	submitEnterDelay = 250 * time.Millisecond
)

// waitOpts 优先使用本轮会话事件，未观察到原生事件时使用终端适配。
type waitOpts struct {
	Poll   time.Duration // 屏幕采样间隔
	Stable time.Duration // 屏幕开始变化后，连续静止多久算完成
	Settle time.Duration // 提交后等待屏幕开始变化的上限
	// Stuck 是卡死检测而非时长上限：只有「无忙碌标记且屏幕无变化」持续
	// 这么久才触发。正在干活的 CLI 永远不会被它掐掉。
	Stuck time.Duration
	// Busy 匹配 TUI 的「工作中」状态行；匹配期间无论屏幕多久没变都不算完成
	// （深度思考/慢工具调用时屏幕会静止）。
	Busy *regexp.Regexp
	// BusyStable 兜底：即便 Busy 持续命中，若屏幕连续这么久【毫无变化】也判完成。
	// 防「自定义 harness 的 busy_pattern 误匹配到屏幕上常驻文本（如提示符/横幅）」
	// 导致每个任务空转到 taskTimeout。真正在干活的 CLI 会流式刷新屏幕，够不到这
	// 个阈值；只有屏幕彻底冻结才触发。<=0 关闭（内置引擎的 busy 标记随忙闲出没，
	// 不需要它）。
	BusyStable time.Duration
	// BusyStuck 是真实交互 CLI 的失活边界：Busy 仍在但去噪后的屏幕长期没有
	// 任何实质变化，通常意味着模型请求或工具卡死。它返回 errStuck 让任务走
	// 正常失败/重试链路，而不是把纯 spinner 当成可持续两小时的有效工作。
	BusyStuck time.Duration
	closed    <-chan struct{}
	native    *nativeTurns
}

// busyRe：claude 与 codex 工作中都渲染 "esc to interrupt"，空闲时消失。
var busyRe = regexp.MustCompile(`(?i)esc to interrupt`)

func defaultWaitOpts() waitOpts {
	return waitOpts{
		Poll:       500 * time.Millisecond,
		Stable:     5 * time.Second,
		Settle:     30 * time.Second,
		Stuck:      10 * time.Minute,
		Busy:       busyRe,
		BusyStable: 0,
		BusyStuck:  10 * time.Minute,
	}
}

// cliSession 一个跑在 PTY 上的交互式 CLI。
type cliSession struct {
	cmd  *exec.Cmd
	ptmx *os.File

	mu   sync.Mutex
	vt   *cvt.Emulator
	done chan struct{}

	waitOnce sync.Once
}

// startSession 在 dir 下启动交互式 CLI 并开始把输出喂给屏幕仿真器。
func startSession(ctx context.Context, dir, bin string, args ...string) (*cliSession, error) {
	return startSessionWithEnv(ctx, dir, bin, nil, args...)
}

// startSessionWithEnv starts the same interactive PTY while adding a small set
// of child-only environment values. It never mutates the worker process
// environment, so multiple local workers cannot overwrite each other's model
// credentials.
func startSessionWithEnv(ctx context.Context, dir, bin string, env []string, args ...string) (*cliSession, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = mergeEnvironment(os.Environ(), env)
	}
	configurePTYProcessTree(cmd)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: termCols, Rows: termRows})
	if err != nil {
		return nil, err
	}
	s := &cliSession{cmd: cmd, ptmx: ptmx, vt: cvt.NewEmulator(termCols, termRows), done: make(chan struct{})}
	s.vt.SetScrollbackSize(termRows)
	// Device and cursor queries expect a reply, including during startup.
	// Drain the emulator's synchronous input pipe for the PTY's lifetime.
	go func() {
		defer s.vt.Close()
		_, _ = io.Copy(ptmx, s.vt)
	}()
	go s.readLoop()
	return s, nil
}

func mergeEnvironment(base, overrides []string) []string {
	replaced := make(map[string]bool, len(overrides))
	for _, item := range overrides {
		name, _, ok := strings.Cut(item, "=")
		if ok && name != "" {
			replaced[name] = true
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, item := range base {
		name, _, _ := strings.Cut(item, "=")
		if !replaced[name] {
			out = append(out, item)
		}
	}
	return append(out, overrides...)
}

func (s *cliSession) readLoop() {
	defer s.vt.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.mu.Lock()
			_, _ = s.vt.Write(buf[:n])
			s.mu.Unlock()
		}
		if err != nil {
			close(s.done)
			s.waitOnce.Do(func() { _ = s.cmd.Wait() })
			return
		}
	}
}

// Screen 当前渲染后的屏幕纯文本。
func (s *cliSession) Screen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vt == nil {
		return ""
	}
	return s.vt.String()
}

// Alive CLI 进程是否还活着。
func (s *cliSession) Alive() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *cliSession) Write(p []byte) error {
	_, err := s.ptmx.Write(p)
	return err
}

// Kill 结束会话（任务级别不需要优雅退出，直接收掉进程与 PTY）。
func (s *cliSession) Kill() {
	_ = s.ptmx.Close()
	if s.cmd.Process != nil {
		_ = killProcessTree(s.cmd.Process)
	}
	s.waitOnce.Do(func() { _ = s.cmd.Wait() })
}

// Startup screens are transport state. A word like "trust" in the
// previous conversation is never enough to send a keystroke on resume.
var (
	bypassPromptRe = regexp.MustCompile(`(?im)^ *warning:? +Claude Code running in Bypass Permissions mode[.! ]*\n(?:[^\n]*\n){0,16} *❯ *1\. *No, exit *\n *2\. *Yes, I accept *$`)
	trustPromptRe  = regexp.MustCompile(`(?im)^ *Do you trust the files in this folder\? *\n(?:[^\n]*\n){0,16} *(?:❯|›) *1\. *Yes, I trust this folder *$`)
	menuItemRe     = regexp.MustCompile(`^[0-9]+[.):、．]`)
	setupPromptRe  = regexp.MustCompile(`(?im)^\s*(?:Choose the text style that looks best with your terminal|Select login method:|Sign in with ChatGPT)\s*$`)
	errCLIClosed   = errors.New("CLI 在交互结束前退出")
	errCLINotReady = errors.New("CLI 启动未就绪，请用工作机服务账号先在本机完成初始化和登录")
)

// Snapshot cursor and screen together. Some terminals draw the input
// border with background colors, leaving blank lines in the text view.
func (s *cliSession) startupScreen() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := -1
	if !s.vt.CursorHidden() {
		row = s.vt.CursorPosition().Y
	}
	return s.vt.String(), row
}

// The placeholder and status bar can be in any language. Inspect the
// last prompt, never a question quoted higher up in a resumed session.
func stockComposerVisible(screen, engine string, cursorRow int) bool {
	lines := strings.Split(strings.TrimRight(screen, " \r\n\t"), "\n")
	glyph := "❯"
	if engine == "codex" {
		glyph = "›"
	}
	for i := len(lines) - 1; i >= max(0, len(lines)-7); i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, glyph) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, glyph))
		if menuItemRe.MatchString(rest) {
			return false
		}
		if i == cursorRow || rest == "" && i == len(lines)-1 {
			return true
		}
		return i > 0 && i+1 < len(lines) &&
			strings.HasPrefix(strings.TrimSpace(lines[i-1]), "──") &&
			strings.HasPrefix(strings.TrimSpace(lines[i+1]), "──")
	}
	return false
}

// Only stock launches can answer their known startup dialogs. A stalled
// dialog, a first-run wizard or an empty screen must not receive a task.
func warmup(ctx context.Context, screen func() (string, int), write func([]byte) error, closed <-chan struct{}, engine string) error {
	timeout := time.NewTimer(25 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var stableSince time.Time
	var answers int
	var answered string
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closed:
			return errCLIClosed
		case <-timeout.C:
			return errCLINotReady
		case <-ticker.C:
		}
		cur, cursorRow := screen()
		if strings.TrimSpace(cur) == "" {
			stableSince = time.Time{}
			continue
		}
		if engine != "" && !stockComposerVisible(cur, engine, cursorRow) {
			stableSince = time.Time{}
			if setupPromptRe.MatchString(cur) {
				return errCLINotReady
			}
			var keys string
			switch {
			case engine == "claude" && bypassPromptRe.MatchString(cur):
				keys = "2\r"
			case trustPromptRe.MatchString(cur):
				keys = "\r"
			default:
				continue // a static menu or banner is not an input prompt
			}
			if keys == answered {
				continue
			}
			answers++
			if answers > maxStartupPromptAnswers {
				return errCLINotReady
			}
			if err := write([]byte(keys)); err != nil {
				return err
			}
			answered = keys
			continue
		}
		if stableSince.IsZero() {
			stableSince = time.Now()
		}
		if time.Since(stableSince) >= 1500*time.Millisecond {
			return nil
		}
	}
}

// writePromptTwoStep 两步投递：bracketed paste 包住多行任务原文（防止文本里的
// 换行被当成提交），停顿后单独发 \r（防 paste 防抖吞掉提交）。
func writePromptTwoStep(write func([]byte) error, prompt string, delay time.Duration) error {
	if err := write([]byte("\x1b[200~" + prompt + "\x1b[201~")); err != nil {
		return err
	}
	time.Sleep(delay)
	return write([]byte("\r"))
}

// submitAndWait 提交一段输入并阻塞到这轮回复结束，返回最终屏幕。
// baseline 在提交前采集：WaitIdle 靠「屏幕先偏离 baseline、再持续静止」判定完成。
func (s *cliSession) submitAndWait(ctx context.Context, text string, o waitOpts) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	o.closed = s.done
	o.native.begin(text)
	if o.native != nil && o.native.state == turnInterrupted {
		return "", errNativeInterrupted
	}
	baseline := s.Screen()
	if err := writePromptTwoStep(s.Write, text, submitEnterDelay); err != nil {
		return "", err
	}
	return waitIdle(ctx, o, baseline, s.Screen)
}

// errStuck 长时间毫无动静（非工作状态）。
type errStuck struct{}

func (errStuck) Error() string { return "CLI 长时间无活动，疑似卡死" }

// waitIdle 有明确执行信号时只等待本轮结束。终端降级路径需先看到屏幕变化，
// 再等待稳定，长期无进展返回失败以免把卡死当成成功。
func waitIdle(ctx context.Context, o waitOpts, baseline string, screen func() string) (string, error) {
	start := time.Now()
	ticker := time.NewTicker(o.Poll)
	defer ticker.Stop()

	moved := false
	last := baseline
	var lastChange time.Time
	lastActivity := start
	settleDeadline := start.Add(o.Settle)
	// busy 兜底用「去噪快照」判是否有实质进展：把滴答计时/心跳/token 计数/spinner
	// 这类纯动画噪声归一掉，避免它们不停使整屏 cur!=last、让 BusyStable 形同虚设。
	busyRef := ""
	var busyRefAt, finishedAt time.Time

	for {
		select {
		case <-ctx.Done():
			return screen(), ctx.Err()
		case <-o.closed:
			return "", errCLIClosed
		case <-ticker.C:
		}

		state, progress := o.native.poll()
		cur := screen()
		if err := ctx.Err(); err != nil {
			return cur, err
		}
		select {
		case <-o.closed:
			return "", errCLIClosed
		default:
		}
		switch state {
		case turnInterrupted:
			return "", errNativeInterrupted
		case turnFinished:
			// Give the PTY the last render even if an old busy hint is still
			// visible in quoted text. The normal evidence checks still apply.
			if finishedAt.IsZero() {
				finishedAt = time.Now()
				continue
			}
			if time.Since(finishedAt) >= min(o.Stable, time.Second) {
				return cur, nil
			}
			continue
		}
		busy := state == turnRunning || o.Busy != nil && o.Busy.MatchString(cur)
		if state == turnRunning && progress {
			busyRefAt = time.Now()
		}
		if busy || cur != last {
			lastActivity = time.Now()
		}
		if o.Stuck > 0 && time.Since(lastActivity) > o.Stuck {
			return cur, errStuck{}
		}

		if !moved {
			if cur != baseline || busy {
				moved = true
				last = cur
				lastChange = time.Now()
			} else if time.Now().After(settleDeadline) && time.Since(lastActivity) >= o.Stable {
				return cur, errStuck{} // 提交后迟迟没有任何反应
			}
			continue
		}

		if busy {
			last = cur
			lastChange = time.Now()
			// 去噪后仍在变=真有实质输出（流式）：重置忙碌兜底计时，继续等。
			d := denoise(cur)
			if busyRefAt.IsZero() || d != busyRef {
				busyRef, busyRefAt = d, time.Now()
				continue
			}
			if o.BusyStuck > 0 && time.Since(busyRefAt) >= o.BusyStuck {
				return cur, errStuck{}
			}
			// 去噪后连续 BusyStable 无实质变化：几乎必是 busy_pattern 误匹配到常驻
			// 文本（提示符/横幅）叠加纯动画，而非真在干活——兜底判完成，避免空转。
			if state == turnUnobserved && o.BusyStable > 0 && time.Since(busyRefAt) >= o.BusyStable {
				return cur, nil
			}
			continue
		}
		busyRefAt = time.Time{} // 离开忙碌态：下次忙碌窗口重新计时
		if cur != last {
			last = cur
			lastChange = time.Now()
			continue
		}
		if time.Since(lastChange) >= o.Stable {
			return cur, nil
		}
	}
}

// 去噪：把纯动画噪声归一，好判断「是否有实质进展」。
//   - 数字串（滴答计时、心跳数、token/peer 计数）→ #
//   - spinner/进度动画字形（盲文点阵 ⠀-⣿ 与常见 |/-\ ·•… 等）→ *
var (
	noiseDigitsRe  = regexp.MustCompile(`[0-9]+`)
	noiseSpinnerRe = regexp.MustCompile(`[\x{2800}-\x{28FF}|/\\\-—·•…◐◓◑◒▁▂▃▄▅▆▇█]+`)
)

func denoise(s string) string {
	s = noiseDigitsRe.ReplaceAllString(s, "#")
	s = noiseSpinnerRe.ReplaceAllString(s, "*")
	return s
}

// tailLines 屏幕最后 n 行有效内容（去掉空行与纯装饰行）。
func tailLines(s string, n int) string {
	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimRight(ln, " ")
		if strings.TrimSpace(ln) == "" || isDecorationLine(ln) {
			continue
		}
		lines = append(lines, ln)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// isDecorationLine 纯边框/提示符/分隔线（TUI 输入框等），进度回传时过滤掉。
func isDecorationLine(s string) bool {
	for _, r := range s {
		switch r {
		case ' ', '─', '│', '╭', '╮', '╰', '╯', '┌', '┐', '└', '┘', '═', '║', '>', '·', '…', '⏵', '⏸', '✳', '✽':
		default:
			return false
		}
	}
	return true
}
