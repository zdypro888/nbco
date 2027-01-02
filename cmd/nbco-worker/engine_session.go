package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/zdypro888/nbco/workerproto"
)

type cliInvocation struct {
	Args               []string
	Env                []string
	ResumeRef          string
	RuntimeFingerprint string
}

const (
	modelSourceCentral   = "central"
	modelSourceLocal     = "local"
	workerModelTokenEnv  = "NBCO_WORKER_MODEL_TOKEN"
	centralCodexProvider = "nbco_central"
)

var uuidSessionRefRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// cliInvocationFor returns the launch options for the configured engine. The
// worker still starts a short-lived interactive process per task; continuity is
// provided by the engine's native session resume when nbco has a safe ref.
func (w *Worker) cliInvocationFor(session SessionInfo, dir string, runtime *EngineRuntime) cliInvocation {
	base := w.cliArgsForRuntime(runtime)
	if w.cfg.Engine == "codex" && runtime != nil && len(w.cfg.Args) == 0 && codexSupportsNoDaemon(w.cfg.Bin) {
		// Provider overrides and the token belong only to this process.
		// Newer clients otherwise warn and fall back to embedded mode.
		base = append(base, "--no-daemon")
	}
	inv := cliInvocation{
		Args:               append([]string(nil), base...),
		RuntimeFingerprint: w.engineRuntimeFingerprint(dir, runtime),
	}
	if runtime != nil {
		inv.Env = []string{workerModelTokenEnv + "=" + w.cfg.Token}
	}
	ref := cleanEngineSessionRef(session.EngineSessionRef)
	if ref == "" || len(w.cfg.Args) > 0 ||
		(session.Engine != "" && session.Engine != w.cfg.Engine) ||
		strings.TrimSpace(session.EngineRuntimeFingerprint) == "" ||
		!strings.EqualFold(session.EngineRuntimeFingerprint, inv.RuntimeFingerprint) {
		return inv
	}
	// A native session owns its original CWD. Resuming it after a workspace
	// remap can make the CLI edit the wrong checkout or carry unrelated context.
	if canonicalDir(session.Workdir) == "" || canonicalDir(session.Workdir) != canonicalDir(dir) {
		return inv
	}
	switch strings.ToLower(strings.TrimSpace(w.cfg.Engine)) {
	case "codex":
		inv.Args = append([]string{"resume"}, base...)
		inv.Args = append(inv.Args, ref)
		inv.ResumeRef = ref
	case "claude":
		inv.Args = append(append([]string(nil), base...), "--resume", ref)
		inv.ResumeRef = ref
	case workerproto.EngineDSH:
		inv.ResumeRef = ref // ACP session/resume, never a command-line argument
	}
	return inv
}

// Probe the selected executable, including app-bundled and backported builds.
// Only the stock CLI receives these flags. No task or credential is supplied.
func codexSupportsNoDaemon(bin string) bool {
	if bin == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--help")
	configureProcessTree(cmd)
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	return err == nil && slices.Contains(strings.Fields(string(out)), "--no-daemon")
}

func (w *Worker) cliArgsForRuntime(runtime *EngineRuntime) []string {
	base := w.cliArgs()
	if runtime == nil || !strings.EqualFold(strings.TrimSpace(w.cfg.Engine), "codex") || len(w.cfg.Args) > 0 {
		return base
	}
	providerPrefix := "model_providers." + centralCodexProvider + "."
	return append(base,
		"--model="+strings.TrimSpace(runtime.Model),
		"-c", "model_provider="+strconv.Quote(centralCodexProvider),
		"-c", providerPrefix+"name="+strconv.Quote("nbco central model"),
		"-c", providerPrefix+"base_url="+strconv.Quote(strings.TrimRight(runtime.BaseURL, "/")),
		"-c", providerPrefix+"env_key="+strconv.Quote(workerModelTokenEnv),
		"-c", providerPrefix+"wire_api="+strconv.Quote("responses"),
	)
}

func (w *Worker) usesCentralModelRuntime() bool {
	return effectiveModelSource(w.cfg) == modelSourceCentral
}

func effectiveModelSource(cfg Config) string {
	if strings.TrimSpace(cfg.Engine) == engineBuiltin {
		return modelSourceCentral
	}
	if !strings.EqualFold(strings.TrimSpace(cfg.Engine), "codex") || len(cfg.Args) > 0 {
		return modelSourceLocal
	}
	if strings.EqualFold(strings.TrimSpace(cfg.ModelSource), modelSourceLocal) {
		return modelSourceLocal
	}
	return modelSourceCentral
}

type runtimeFingerprintFile struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}

// engineRuntimeFingerprint identifies the local runtime assumptions captured
// by a native CLI session. It deliberately hashes, rather than uploads, config
// files and environment values. The server only needs an equality token to
// decide whether a stored native session is still safe to resume.
func (w *Worker) engineRuntimeFingerprint(dir string, runtime *EngineRuntime) string {
	engine := strings.ToLower(strings.TrimSpace(w.cfg.Engine))
	bin := strings.TrimSpace(w.cfg.Bin)
	if bin == "" {
		bin = engine
	}
	resolvedBin := bin
	if path, err := exec.LookPath(bin); err == nil {
		resolvedBin = canonicalDir(path)
	}

	files := make([]runtimeFingerprintFile, 0)
	for _, path := range w.engineRuntimeFiles(engine, dir) {
		files = append(files, w.fingerprintRuntimeFile(engine, path))
	}
	environment := w.engineRuntimeEnvironment(engine)
	payload := struct {
		Version     int                      `json:"version"`
		Engine      string                   `json:"engine"`
		Binary      string                   `json:"binary"`
		CLIVersion  string                   `json:"cli_version"`
		Args        []string                 `json:"args"`
		Files       []runtimeFingerprintFile `json:"files"`
		Environment []string                 `json:"environment"`
		Runtime     *EngineRuntime           `json:"runtime,omitempty"`
		DSHModel    string                   `json:"dsh_model,omitempty"`
		LocalSkills []string                 `json:"local_skills,omitempty"`
	}{
		Version: 1, Engine: engine, Binary: resolvedBin, CLIVersion: cliVersion(bin),
		Args: append([]string(nil), w.cliArgsForRuntime(runtime)...), Files: files, Environment: environment,
		Runtime: runtime,
	}
	if engine == workerproto.EngineDSH {
		payload.DSHModel = strings.TrimSpace(w.cfg.DSHModel)
	}
	for _, s := range w.cfg.localSkills {
		payload.LocalSkills = append(payload.LocalSkills, s.digest)
	}
	raw, _ := json.Marshal(payload)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (w *Worker) fingerprintRuntimeFile(engine, path string) runtimeFingerprintFile {
	if engine == "codex" && w.isCodexConfigPath(path) {
		return fingerprintCodexConfig(path)
	}
	if engine == "claude" {
		root, state := claudeConfigPaths()
		switch path {
		case canonicalDir(state):
			return fingerprintClaudeConfig(path, true)
		case canonicalDir(filepath.Join(root, "settings.json")):
			return fingerprintClaudeConfig(path, false)
		}
	}
	return fingerprintFile(path)
}

func claudeConfigPaths() (root, state string) {
	if root = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); root != "" {
		return root, filepath.Join(root, ".claude.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")
}

// Claude rewrites both files on startup. Keep actual settings, account,
// permissions, plugins and MCP configuration, not UI counters or prior
// session measurements. Unrecognized settings still participate in the digest.
func fingerprintClaudeConfig(path string, history bool) runtimeFingerprintFile {
	entry := runtimeFingerprintFile{Path: path, State: "missing"}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			entry.State = "unreadable"
		}
		return entry
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) != nil || cfg == nil {
		return fingerprintBytes(entry, raw, "present_raw")
	}
	delete(cfg, "theme")
	if history {
		for _, k := range []string{"numStartups", "tipsHistory", "tipLifetimeShownCounts", "seenNotifications", "lastReleaseNotesSeen", "lastOnboardingVersion"} {
			delete(cfg, k)
		}
		for k := range cfg {
			if strings.HasPrefix(k, "officialMarketplaceAutoInstall") {
				delete(cfg, k)
			}
		}
		projects, _ := cfg["projects"].(map[string]any)
		for _, rawProject := range projects {
			project, _ := rawProject.(map[string]any)
			delete(project, "projectOnboardingSeenCount")
			for key := range project {
				// Historical session IDs, shutdown, timings, cost and usage.
				if strings.HasPrefix(key, "last") {
					delete(project, key)
				}
			}
		}
	}
	if len(cfg) == 0 {
		return entry
	}
	canonical, err := json.Marshal(cfg)
	if err != nil {
		return fingerprintBytes(entry, raw, "present_raw")
	}
	return fingerprintBytes(entry, canonical, "present")
}

func (w *Worker) isCodexConfigPath(path string) bool {
	home, _ := os.UserHomeDir()
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	path = canonicalDir(path)
	if path == canonicalDir(filepath.Join(codexHome, "config.toml")) {
		return true
	}
	return strings.HasSuffix(filepath.ToSlash(path), "/.codex/config.toml")
}

// fingerprintCodexConfig excludes local UI bookkeeping and trust acknowledgements
// which Codex rewrites during normal startup. Model, provider, features, sandbox,
// MCP and every other runtime-affecting setting remain in the canonical digest.
// Without this semantic normalization, an unrelated TUI counter would rotate the
// native session on every task and defeat continuity.
func fingerprintCodexConfig(path string) runtimeFingerprintFile {
	path = canonicalDir(path)
	entry := runtimeFingerprintFile{Path: path, State: "missing"}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			entry.State = "unreadable"
		}
		return entry
	}
	var cfg map[string]any
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return fingerprintBytes(entry, raw, "present_raw")
	}
	delete(cfg, "projects")
	delete(cfg, "tui")
	// First launch can create config.toml with only [tui] bookkeeping.
	// It has the same runtime settings as an absent config.
	if len(cfg) == 0 {
		return entry
	}
	canonical, err := json.Marshal(cfg)
	if err != nil {
		return fingerprintBytes(entry, raw, "present_raw")
	}
	return fingerprintBytes(entry, canonical, "present")
}

func fingerprintBytes(entry runtimeFingerprintFile, data []byte, state string) runtimeFingerprintFile {
	entry.State = state
	entry.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
	return entry
}

func (w *Worker) engineRuntimeFiles(engine, dir string) []string {
	home, _ := os.UserHomeDir()
	paths := make([]string, 0, len(w.cfg.SessionRuntimeFiles)+8)
	switch engine {
	case "codex":
		codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexHome == "" {
			codexHome = filepath.Join(home, ".codex")
		}
		paths = append(paths, filepath.Join(codexHome, "config.toml"))
		paths = append(paths, ancestorRuntimeFiles(dir, ".codex/config.toml")...)
	case "claude":
		root, state := claudeConfigPaths()
		paths = append(paths,
			filepath.Join(root, "settings.json"),
			filepath.Join(root, "settings.local.json"),
			state,
		)
		paths = append(paths, ancestorRuntimeFiles(dir, ".mcp.json")...)
		paths = append(paths, ancestorRuntimeFiles(dir, ".claude/settings.json")...)
		paths = append(paths, ancestorRuntimeFiles(dir, ".claude/settings.local.json")...)
	case workerproto.EngineDSH:
		root := firstNonEmpty(os.Getenv("DSH_HOME"), filepath.Join(home, ".dsh"))
		for _, file := range []string{"cordis.yml", "cordis.patch.yml", "package.json"} {
			paths = append(paths, filepath.Join(root, "profiles", "acp", file))
		}
	}
	for _, path := range w.cfg.SessionRuntimeFiles {
		paths = append(paths, expandRuntimePath(path, home))
	}
	return dedupeSortedPaths(paths)
}

func (w *Worker) engineRuntimeEnvironment(engine string) []string {
	prefixes := []string(nil)
	switch engine {
	case "codex":
		prefixes = []string{"CODEX_", "OPENAI_"}
	case "claude":
		prefixes = []string{"ANTHROPIC_", "CLAUDE_"}
	case workerproto.EngineDSH:
		prefixes = []string{"DSH_", "DEEPSEEK_"}
	}
	exact := make(map[string]bool, len(w.cfg.SessionRuntimeEnv))
	for _, name := range w.cfg.SessionRuntimeEnv {
		if name = strings.TrimSpace(name); name != "" {
			exact[name] = true
		}
	}
	values := make([]string, 0)
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		matched := exact[name]
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if matched {
			values = append(values, item)
			delete(exact, name)
		}
	}
	for name := range exact {
		values = append(values, name+"=<unset>")
	}
	sort.Strings(values)
	return values
}

func fingerprintFile(path string) runtimeFingerprintFile {
	path = canonicalDir(path)
	entry := runtimeFingerprintFile{Path: path, State: "missing"}
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			entry.State = "unreadable"
		}
		return entry
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		entry.State = "unreadable"
		return entry
	}
	entry.State = "present"
	entry.Digest = fmt.Sprintf("%x", h.Sum(nil))
	return entry
}

func ancestorRuntimeFiles(dir, relative string) []string {
	dir = canonicalDir(dir)
	if dir == "" {
		return nil
	}
	var paths []string
	for {
		paths = append(paths, filepath.Join(dir, filepath.FromSlash(relative)))
		parent := filepath.Dir(dir)
		if parent == dir {
			return paths
		}
		dir = parent
	}
}

func expandRuntimePath(path, home string) string {
	path = os.ExpandEnv(strings.TrimSpace(path))
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	return path
}

func dedupeSortedPaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		path = canonicalDir(path)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func cleanEngineSessionRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if !uuidSessionRefRe.MatchString(ref) {
		return ""
	}
	return strings.ToLower(ref)
}

func (w *Worker) detectEngineSessionRef(dir string, since time.Time, marker string) string {
	if w.cfg.Engine != "codex" || len(w.cfg.Args) != 0 || marker == "" {
		return ""
	}
	ref, err := codexSessionRef(dir, since, marker)
	if err != nil {
		log.Printf("探测 Codex 原生会话失败（不影响提交）: %v", err)
		return ""
	}
	return ref
}

func codexSessionsDir() (string, error) {
	root := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".codex")
	}
	return filepath.Join(root, "sessions"), nil
}

func codexSessionRef(dir string, since time.Time, marker string) (string, error) {
	root, err := codexSessionsDir()
	if err != nil {
		return "", err
	}
	return latestJSONLSessionRef(root, dir, since, marker)
}

type sessionMeta struct {
	Path      string
	ID        string
	CWD       string
	Timestamp time.Time
}

// An mtime or working directory alone cannot distinguish simultaneous clients.
// A candidate must contain our exact first-prompt echo nonce in a user input.
// If a transcript was duplicated, do not guess which one to resume.
func latestJSONLSessionRef(root, dir string, since time.Time, marker string) (string, error) {
	meta, err := findCodexSession(root, dir, since, marker, "")
	return meta.ID, err
}

// A resume already has a validated identity. Locate it by exact filename
// suffix and verify the session header instead of reading other transcripts.
func findCodexSession(root, dir string, since time.Time, marker, ref string) (sessionMeta, error) {
	dir = canonicalDir(dir)
	if root == "" || dir == "" || ref == "" && marker == "" {
		return sessionMeta{}, nil
	}
	var found sessionMeta
	cutoff := since.Add(-2 * time.Second)
	if ref != "" {
		cutoff = time.Time{}
		marker = ""
	}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() || !strings.HasSuffix(path, ref+".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(cutoff) {
			return nil
		}
		meta := readSessionMeta(path, dir, cutoff, marker)
		if meta.ID == "" || ref != "" && meta.ID != ref {
			return nil
		}
		if found.ID != "" {
			found = sessionMeta{}
			return filepath.SkipAll
		}
		meta.Path = path
		found = meta
		return nil
	})
	return found, err
}

func readSessionMeta(path, dir string, cutoff time.Time, marker string) sessionMeta {
	f, err := os.Open(path)
	if err != nil {
		return sessionMeta{}
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 4<<20))
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	var meta sessionMeta
	for sc.Scan() {
		if meta.ID == "" {
			meta = parseCodexSessionLine(sc.Bytes())
			if meta.ID == "" {
				continue
			}
			if canonicalDir(meta.CWD) != dir || !meta.Timestamp.IsZero() && meta.Timestamp.Before(cutoff) {
				return sessionMeta{}
			}
			if marker == "" {
				return meta
			}
			continue
		}
		if bytes.Contains(sc.Bytes(), []byte(marker)) && isCodexUserInput(sc.Bytes(), marker) {
			return meta
		}
	}
	return sessionMeta{}
}

func isCodexUserInput(line []byte, marker string) bool {
	return marker != "" && strings.Contains(codexInputText(line), marker)
}

func codexInputText(line []byte) string {
	var item struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string                        `json:"type"`
			Role    string                        `json:"role"`
			Message string                        `json:"message"`
			Content []struct{ Type, Text string } `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &item) != nil {
		return ""
	}
	p := item.Payload
	if item.Type == "event_msg" && p.Type == "user_message" {
		return p.Message
	}
	var text strings.Builder
	if item.Type == "response_item" && p.Type == "message" && p.Role == "user" {
		for _, b := range p.Content {
			if b.Type == "input_text" {
				text.WriteString(b.Text)
			}
		}
	}
	return text.String()
}

func parseCodexSessionLine(line []byte) sessionMeta {
	var raw struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			SessionID string          `json:"session_id"`
			Source    json.RawMessage `json:"source"`
			ID        string          `json:"id"`
			CWD       string          `json:"cwd"`
			Timestamp string          `json:"timestamp"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return sessionMeta{}
	}
	if raw.Type != "session_meta" || bytes.Contains(raw.Payload.Source, []byte(`"subagent"`)) {
		return sessionMeta{}
	}
	id := cleanEngineSessionRef(raw.Payload.SessionID)
	if id == "" {
		id = cleanEngineSessionRef(raw.Payload.ID)
	}
	return sessionMeta{ID: id, CWD: raw.Payload.CWD, Timestamp: parseSessionTime(firstNonEmpty(raw.Payload.Timestamp, raw.Timestamp))}
}

func parseSessionTime(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, v); err == nil {
			return t
		}
	}
	return time.Time{}
}

func canonicalDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	// A not-yet-created config under a symlinked home (for example macOS
	// /tmp) must keep the same canonical path after the first launch.
	for base := dir; ; base = filepath.Dir(base) {
		real, err := filepath.EvalSymlinks(base)
		if err == nil {
			if tail, err := filepath.Rel(base, dir); err == nil {
				return filepath.Join(real, tail)
			}
			break
		}
		if !os.IsNotExist(err) || base == filepath.Dir(base) {
			break
		}
	}
	return filepath.Clean(dir)
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
