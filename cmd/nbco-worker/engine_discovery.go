package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/zdypro888/nbco/workerproto"
)

// Service managers often start with a shorter PATH than an interactive login.
// Only known CLI names get extra locations. An explicit wrapper must never
// be silently replaced with another binary of the same name.
func enginePaths(name, platform, home string) []string {
	paths := []string{name}
	if !slices.Contains(workerproto.CLIEngines(), name) {
		return paths
	}
	if filepath.IsAbs(home) {
		paths = append(paths, filepath.Join(home, ".local", "bin", name))
	}
	if platform == "darwin" {
		apps := map[string][]string{
			"codex":               {"Codex.app/Contents/Resources/codex", "ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"},
			workerproto.EngineDSH: {"DeepSeek Harness.app/Contents/Resources/runtime/cli/bin/dsh"},
		}
		paths = append(paths, filepath.Join("/opt/homebrew/bin", name))
		for _, app := range apps[name] {
			if filepath.IsAbs(home) {
				paths = append(paths, filepath.Join(home, "Applications", app))
			}
			paths = append(paths, filepath.Join("/Applications", app))
		}
	}
	if platform != "windows" {
		paths = append(paths, filepath.Join("/usr/local/bin", name), filepath.Join("/usr/bin", name))
	}
	return paths
}

func findEngine(name string) string {
	home, _ := os.UserHomeDir()
	for _, candidate := range enginePaths(name, runtime.GOOS, home) {
		if path, err := exec.LookPath(candidate); err == nil {
			// Relative paths must be explicit (e.g. -bin ./my-wrapper).
			if filepath.IsAbs(path) {
				return path
			}
			if filepath.Base(candidate) != candidate {
				if absolute, err := filepath.Abs(path); err == nil {
					return absolute
				}
			}
		}
	}
	return ""
}

func installedEngines(cfg Config) []string {
	installed := []string{}
	for _, name := range workerproto.CLIEngines() {
		if findEngine(name) != "" || (cfg.Engine == name && cfg.Bin != "" && findEngine(cfg.Bin) != "") {
			installed = append(installed, name)
		}
	}
	return installed
}

// This diagnostic works before binding and never starts any of the programs.
func printEngines() {
	for _, name := range workerproto.CLIEngines() {
		path := findEngine(name)
		if path == "" {
			path = "未找到"
		}
		fmt.Printf("%s\t%s\n", name, path)
	}
	fmt.Println("builtin\t内置智能体（由中枢提供模型）")
	fmt.Println("仅检查程序位置，未启动引擎、验证登录或领取任务。")
}

// Apply identical selection rules for a service and a foreground worker.
// Never run an old engine's flags or executable after an engine override.
func selectEngine(cfg *Config, engine, bin string) error {
	engine, bin = strings.TrimSpace(engine), strings.TrimSpace(bin)
	cfg.Engine = strings.TrimSpace(cfg.Engine)
	if engine != "" && engine != cfg.Engine {
		cfg.Engine, cfg.Bin, cfg.Args, cfg.BusyPattern = engine, "", nil, ""
	}
	if cfg.Engine == "" {
		cfg.Engine = "claude"
	}
	if cfg.Engine == engineBuiltin {
		cfg.Bin = engineBuiltin
		return nil
	}
	if cfg.Engine == workerproto.EngineDSH && (len(cfg.Args) != 0 || strings.EqualFold(cfg.ModelSource, modelSourceCentral)) {
		return fmt.Errorf("DSH 使用本机交互式 ACP，请移除自定义 args 并使用本地模型来源")
	}
	if bin != "" {
		cfg.Bin = bin
	}
	if cfg.Bin == "" {
		cfg.Bin = cfg.Engine
	}
	if resolved := findEngine(cfg.Bin); resolved != "" {
		cfg.Bin = resolved
		return nil
	}
	return fmt.Errorf("未找到工作机程序 %q，请安装对应引擎或用 -bin 指定路径", cfg.Bin)
}

// Keep the original built-in fallback for the stock CLI defaults. An
// explicitly local model or custom executable must not change providers.
func canFallbackToBuiltin(cfg Config) bool {
	return (cfg.Engine == "claude" || cfg.Engine == "codex") &&
		cfg.Bin == cfg.Engine && len(cfg.Args) == 0 && !strings.EqualFold(strings.TrimSpace(cfg.ModelSource), modelSourceLocal)
}
