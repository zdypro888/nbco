package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/zdypro888/nbco/workerproto"
)

func workerVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	var revision, suffix string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value[:min(12, len(setting.Value))]
		case "vcs.modified":
			if setting.Value == "true" {
				suffix = "-dirty"
			}
		}
	}
	if revision == "" {
		return "dev"
	}
	return revision + suffix
}

type localInventory struct{ engines, tools []string }

func inspectInventory(cfg Config) localInventory {
	tools := availableTools(cfg.ReportTools, commandExists)
	for _, s := range cfg.localSkills {
		tools = append(tools, "skill:"+s.name)
	}
	return localInventory{installedEngines(cfg), tools}
}

func collectCapabilities(cfg Config) CapabilityReport {
	return inspectInventory(cfg).report(cfg)
}

func (inventory localInventory) report(cfg Config) CapabilityReport {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	engine := strings.TrimSpace(cfg.Engine)
	bin := strings.TrimSpace(cfg.Bin)
	if bin == "" {
		bin = engine
	}
	caps := []string{"shell", "files", "text", "run-protocol-v2", workerproto.ResponsesCapability}
	switch strings.ToLower(engine) {
	case "claude", "codex":
		caps = append(caps, "code", "repo", "interactive-pty")
	case workerproto.EngineDSH:
		caps = append(caps, "code", "repo", "interactive-acp")
	case engineBuiltin:
		caps = append(caps, "commands", "light-agent")
	default:
		caps = append(caps, "interactive-pty", "custom-engine")
	}
	caps = append(caps, inventory.tools...)
	var version string
	if engine != engineBuiltin {
		version = cliVersion(bin)
	}
	return CapabilityReport{
		Engine: engine, CLIName: bin, CLIVersion: version,
		OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Workdir: home,
		Capabilities: dedupeStrings(caps),
		Metadata: map[string]any{
			"installed_engines":  inventory.engines,
			"session_workspaces": cfg.SessionWorkspaces,
			"busy_pattern":       cfg.BusyPattern,
			"args_count":         len(cfg.Args),
			"model_source":       effectiveModelSource(cfg),
			"worker_version":     workerVersion(),
		},
	}
}

var executableLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,62}$`)

// Report the tool that is present. An interpreter alone does not establish
// that document libraries, OCR or image processing are installed.
func availableTools(extra []string, exists func(string) bool) []string {
	var caps []string
	if exists("python3") || exists("python") {
		caps = append(caps, "python")
	}
	for _, name := range []string{"go", "git", "pdftotext", "xlsx2csv", "libreoffice", "magick", "tesseract"} {
		if exists(name) {
			caps = append(caps, name)
		}
	}
	for _, name := range extra[:min(len(extra), 32)] {
		if executableLabel.MatchString(name) && exists(name) {
			caps = append(caps, "tool:"+name)
		}
	}
	return caps
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func cliVersion(bin string) string {
	if strings.TrimSpace(bin) == "" || !commandExists(bin) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	return clipHead(strings.TrimSpace(out.String()), 240)
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(strings.ToLower(s))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
