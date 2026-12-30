// nbco-worker：装在工作机上的 AI 员工 client。
// 轮询 nbco 领取分配给自己的任务，用 PTY 驱动 claude/codex 交互式执行，
// 把终端输出实时回传作为进度，完成后提交验收。
// 机器上没有 claude/codex 时自动回退内置智能体（engine=builtin）：中枢模型
// 当大脑、本机 shell 当手脚，能力较弱但同样能领活干活。
//
//	nbco-worker bind [-config path] <server> <绑定码|token>   # 绑定，写本机配置
//	nbco-worker bootstrap [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli] <server> <绑定码|token>
//	                                                       # 绑定并安装为系统服务
//	nbco-worker run [-config path]                      # 上线接活
//
// 凭据支持两种：create_worker 给出的一次性绑定码（wbc_ 前缀，兑换后写入换来的
// access token），或已有的 Worker Access Token（兼容旧流程）。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/zdypro888/nbco/workerproto"
)

const workerConfigEnv = "NBCO_WORKER_CONFIG"

// Config 本机配置（bind 写入，run 读取）。
type Config struct {
	Server     string `json:"server"`      // nbco 基地址，如 http://127.0.0.1:8900
	Token      string `json:"token"`       // Worker Access Token（bind 时用一次性绑定码兑换写入）
	WorkerID   int64  `json:"worker_id"`   // token 对应的 worker 用户 ID（bind 时校验写入）
	WorkerName string `json:"worker_name"` // token 对应的 worker 名字（bind 时校验写入）
	// PendingBindHash marks a locally persisted candidate token that may already
	// have crossed the server's one-time bind boundary. It contains only a hash
	// of the bind code and is cleared after identity recovery succeeds.
	PendingBindHash string `json:"pending_bind_hash,omitempty"`
	Engine          string `json:"engine"` // 引擎名：claude | codex | dsh | builtin（内置智能体，无 CLI 也能干活），或自定义（配 bin+args）
	Bin             string `json:"bin"`    // CLI 可执行文件，默认同 engine
	// ModelSource controls who supplies the model runtime for supported CLIs.
	// "central" routes Codex through nbco so the model and upstream credential
	// stay aligned with the hub; "local" preserves the CLI's own login/config.
	// Builtin is always central. Stock Codex defaults to central, other CLIs to local.
	ModelSource string `json:"model_source,omitempty"`
	// Optional local ACP provider/model ID. Empty keeps the DSH profile default.
	DSHModel string `json:"dsh_model,omitempty"`
	// 深执行引擎可插拔（前瞻「买管道、留业务」）：把任意交互式 harness（如
	// swarm 编排器 ruflo/claude-flow 的交互 REPL）配成一个引擎，无需改代码。
	// 仍守 PTY 交互铁律——只是换掉「启动哪个 CLI、怎么判完成」。
	Args        []string `json:"args"`         // 自定义启动参数（非空则覆盖内置 claude/codex 默认参数）
	BusyPattern string   `json:"busy_pattern"` // 自定义「工作中」状态行正则（完成检测用；空=默认 "esc to interrupt"）
	// SessionRuntimeFiles / SessionRuntimeEnv extend the automatic engine
	// fingerprint for custom wrappers and provider-specific configuration. Only
	// a SHA-256 digest is sent to nbco; file contents and environment values stay
	// on the worker machine.
	SessionRuntimeFiles []string `json:"session_runtime_files,omitempty"`
	SessionRuntimeEnv   []string `json:"session_runtime_env,omitempty"`
	// SessionWorkspaces pins topic scopes to real directories. Example:
	// {"repo:nbco":"/root/src/nbco"} lets code/deploy tasks resume the nbco
	// codebase workspace while unrelated document-analysis tasks use their own
	// nbco-work session directory.
	SessionWorkspaces map[string]string `json:"session_workspaces,omitempty"`
	// ReportTools adds names to look up on PATH. Never start these programs
	// or publish paths, arguments or environment values during discovery.
	ReportTools []string `json:"report_tools,omitempty"`
	// Only explicit local directories are trusted. Never accept skill paths
	// from a task or look for manifests in a user-supplied checkout.
	SkillPaths  []string `json:"skill_paths,omitempty"`
	localSkills []localSkill
}

func configPath(override string) string {
	if override != "" {
		return override
	}
	if env := os.Getenv(workerConfigEnv); env != "" {
		return env
	}
	dir, _ := os.UserHomeDir()
	return filepath.Join(dir, ".nbco-worker.json")
}

func validateModelSource(value string) error {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", modelSourceCentral, modelSourceLocal:
		return nil
	default:
		return fmt.Errorf("model_source 仅支持 %q 或 %q", modelSourceCentral, modelSourceLocal)
	}
}

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "engines":
		printEngines()
	case "version", "--version":
		fmt.Printf("nbco-worker %s\n", workerVersion())
	case "bind":
		bind(os.Args[2:])
	case "bootstrap":
		bootstrap(os.Args[2:])
	case "run":
		run(os.Args[2:])
	case "once":
		once(os.Args[2:])
	case "status":
		status(os.Args[2:])
	case "doctor":
		doctor(os.Args[2:])
	case "workspace":
		workspace(os.Args[2:])
	case "install-service":
		installService(os.Args[2:])
	case "uninstall-service":
		uninstallService(os.Args[2:])
	case "service-status", "logs":
		serviceStatus(os.Args[1], os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `用法：
  nbco-worker bind [-config path] <server> <-|绑定码|token>
  nbco-worker bootstrap [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli] [-install-service=true] [-name name] <server> <-|绑定码|token>
  nbco-worker run [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
  nbco-worker once [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
  nbco-worker version
  nbco-worker engines
  nbco-worker status [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
  nbco-worker doctor [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
  nbco-worker workspace [-config path]
  nbco-worker logs [-config path] [-name name]
  nbco-worker install-service [-config path] [-engine claude|codex|dsh|builtin] [-bin /path/to/cli] [-name name]
  nbco-worker uninstall-service [-config path] [-name name]
  nbco-worker service-status [-config path] [-name name]

最后一项使用 - 会从标准输入读取绑定码，在终端输入时隐藏内容。
也兼容直接传入一次性 wbc_ 绑定码或已有的 Worker Access Token。
也可用 NBCO_WORKER_CONFIG 指定配置文件。`)
	os.Exit(2)
}

func bind(args []string) {
	fs := flag.NewFlagSet("bind", flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	_ = fs.Parse(args)
	if fs.NArg() < 2 {
		usage()
	}
	cfg, path := bindConfig(*cfgFile, fs.Arg(0), fs.Arg(1), Config{Engine: "claude"})
	fmt.Printf("已绑定 worker #%d %s 到 %s，配置文件：%s。运行 nbco-worker run -config %s 上线接活。\n",
		cfg.WorkerID, cfg.WorkerName, cfg.Server, path, path)
}

func bootstrap(args []string) {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	engine := fs.String("engine", "claude", "引擎：claude | codex | dsh | builtin（内置智能体）")
	bin := fs.String("bin", "", "CLI 可执行文件路径")
	install := fs.Bool("install-service", true, "绑定后安装并启动系统服务")
	name := fs.String("name", "", "服务名（同机多 worker 时建议指定）")
	_ = fs.Parse(args)
	if fs.NArg() < 2 {
		usage()
	}
	base := Config{}
	if err := selectEngine(&base, *engine, *bin); err != nil && !canFallbackToBuiltin(base) {
		log.Fatal(err)
	}
	cfg, path := bindConfig(*cfgFile, fs.Arg(0), fs.Arg(1), base)
	fmt.Printf("已绑定 worker #%d %s 到 %s，配置文件：%s。\n", cfg.WorkerID, cfg.WorkerName, cfg.Server, path)
	if *install {
		if err := installServiceForConfig(path, *engine, *bin, *name); err != nil {
			log.Fatalf("安装系统服务失败: %v", err)
		}
		fmt.Println("系统服务已安装并启动。")
	}
}

func validateWorkerServer(server string) error {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return errors.New("请填写完整的中枢地址，例如 https://nbco.example.com，地址中不能包含账号、密码或查询参数")
	}
	return nil
}

func validateWorkerConnection(server, token string) error {
	if err := validateWorkerServer(server); err != nil {
		return err
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n\x00") {
		return errors.New("缺少有效的工作机凭据，请检查绑定码或重新绑定")
	}
	return nil
}

// The dash form keeps one-time codes out of command history and service args.
func readWorkerBinding(in *os.File) (string, error) {
	fd := int(in.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "请输入绑定码，输入时不会显示内容，然后按回车：")
		value, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", errors.New("未能读取绑定码，请重试")
		}
		return strings.TrimSpace(string(value)), nil
	}
	scanner := bufio.NewScanner(in)
	if !scanner.Scan() {
		return "", errors.New("未从标准输入读取到绑定码")
	}
	return strings.TrimSpace(scanner.Text()), nil
}

func bindConfig(cfgFile, server, token string, base Config) (Config, string) {
	server, token = strings.TrimSpace(server), strings.TrimSpace(token)
	if token == "-" {
		if err := validateWorkerServer(server); err != nil {
			log.Fatal(err)
		}
		input, err := readWorkerBinding(os.Stdin)
		if err != nil {
			log.Fatal(err)
		}
		token = input
	}
	if err := validateWorkerConnection(server, token); err != nil {
		log.Fatal(err)
	}
	cfg := base
	cfg.Server = server
	cfg.Token = token
	if cfg.Engine == "" {
		cfg.Engine = "claude"
	}
	if err := validateModelSource(cfg.ModelSource); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	path := configPath(cfgFile)
	redeemed := false
	if isBindCode(token) {
		recoveryHash := bindCodeRecoveryHash(token)
		candidate := ""
		previous, previousErr := loadConfig(path)
		previousExists := previousErr == nil
		if previousErr != nil && !errors.Is(previousErr, os.ErrNotExist) {
			cancel()
			log.Fatalf("读取现有 Worker 配置失败，未开始绑定: %v", previousErr)
		}
		reusingPending := previousExists && previous.Server == cfg.Server &&
			previous.PendingBindHash == recoveryHash && strings.TrimSpace(previous.Token) != ""
		if reusingPending {
			candidate = previous.Token
		}
		if candidate == "" {
			var err error
			candidate, err = newWorkerAccessToken()
			if err != nil {
				cancel()
				log.Fatalf("生成 Worker Access Token 失败: %v", err)
			}
		}
		if !reusingPending {
			if err := preservePreBindConfig(path, previous, previousExists); err != nil {
				cancel()
				log.Fatalf("保存绑定前 Worker 配置失败，绑定码尚未消费: %v", err)
			}
		}
		// Persist before consuming the one-time code. If the process or network
		// stops after server commit, the next bind attempt reuses this candidate
		// and authenticates it instead of asking for another code.
		cfg.Token = candidate
		cfg.WorkerID = 0
		cfg.WorkerName = ""
		cfg.PendingBindHash = recoveryHash
		if err := saveConfig(path, cfg); err != nil {
			cancel()
			log.Fatalf("保存待兑换 Worker Token 失败（绑定码尚未消费）: %v", err)
		}
		res, err := newClient(cfg.Server, "").RedeemBindCodeWithToken(ctx, token, candidate)
		if err != nil {
			cancel()
			if definitiveClientRejection(err) {
				if restoreErr := restorePreBindConfig(path); restoreErr != nil {
					log.Fatalf("绑定码被服务端拒绝（%v），且恢复原 Worker 配置失败: %v", err, restoreErr)
				}
				log.Fatalf("绑定码被服务端拒绝，原 Worker 配置已恢复: %v", err)
			}
			log.Fatalf("绑定码兑换状态未确认: %v；候选 Token 已安全保存在 %s，使用同一绑定码重试可继续恢复", err, path)
		}
		cfg.Token = res.Token
		cfg.WorkerID = res.WorkerID
		cfg.WorkerName = res.WorkerName
		cfg.PendingBindHash = ""
		if err := saveConfig(path, cfg); err != nil {
			cancel()
			log.Fatalf("绑定码已兑换，但写最终配置失败: %v；候选 Token 已提前保存在同一配置文件，可用该 Token 重新 bind", err)
		}
		if err := clearPreBindConfig(path); err != nil {
			log.Printf("警告：新绑定已完成，但清理绑定前配置快照失败: %v", err)
		}
		redeemed = true
	}
	ident, err := newClient(cfg.Server, cfg.Token).Me(ctx)
	cancel()
	if err != nil {
		if redeemed {
			// token 已安全落盘，校验失败只是网络问题：提示直接上线即可，绝不 Fatal 丢绑定。
			log.Printf("警告：token 已保存到 %s，但身份校验暂时失败（%v）；网络恢复后直接运行 nbco-worker run 即可上线", path, err)
			return cfg, path
		}
		log.Fatalf("校验 Worker Access Token 失败: %v", err)
	}
	if !ident.IsWorker {
		log.Fatalf("这个凭据属于真人员工 #%d %s，不是 worker；请使用 create_worker/issue_worker_bind_code 生成的一次性 worker 绑定码", ident.ID, ident.Name)
	}
	cfg.WorkerID = ident.ID
	cfg.WorkerName = ident.Name
	cfg.PendingBindHash = ""
	if err := saveConfig(path, cfg); err != nil {
		log.Fatalf("写配置失败: %v", err)
	}
	return cfg, path
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	engine := fs.String("engine", "", "覆盖引擎：claude | codex | dsh | builtin（内置智能体）")
	bin := fs.String("bin", "", "覆盖 CLI 可执行文件路径")
	_ = fs.Parse(args)

	cfg, path := loadConfigForRun(*cfgFile, *engine, *bin)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ident := waitForWorkerIdentity(ctx, cfg)
	cfg.WorkerID = ident.ID
	cfg.WorkerName = ident.Name

	w := newWorker(cfg)
	log.Printf("nbco-worker 上线：worker=#%d %s config=%s server=%s engine=%s", cfg.WorkerID, cfg.WorkerName, path, cfg.Server, cfg.Engine)
	w.Loop(ctx)
	log.Println("已下线")
}

func once(args []string) {
	fs := flag.NewFlagSet("once", flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	engine := fs.String("engine", "", "覆盖引擎：claude | codex | dsh | builtin（内置智能体）")
	bin := fs.String("bin", "", "覆盖 CLI 可执行文件路径")
	_ = fs.Parse(args)
	cfg, _ := loadConfigForRun(*cfgFile, *engine, *bin)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	ident := waitForWorkerIdentity(ctx, cfg)
	cfg.WorkerID = ident.ID
	cfg.WorkerName = ident.Name
	ok, err := newWorker(cfg).RunOnce(ctx)
	if err != nil {
		stop()
		log.Fatalf("单次执行失败: %v", err)
	}
	if !ok {
		log.Println("当前没有可领取任务。")
	}
	stop()
}

func loadConfigForRun(cfgFile, engine, bin string) (Config, string) {
	path := configPath(cfgFile)
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("未绑定（%v）。先运行 nbco-worker bind -config %s <server> <一次性worker绑定码>", err, path)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Fatalf("配置损坏: %v", err)
	}
	cfg.Server = strings.TrimSpace(cfg.Server)
	cfg.Token = strings.TrimSpace(cfg.Token)
	if err := validateWorkerConnection(cfg.Server, cfg.Token); err != nil {
		log.Fatal(err)
	}
	if err := validateModelSource(cfg.ModelSource); err != nil {
		log.Fatal(err)
	}
	if err := selectEngine(&cfg, engine, bin); err != nil {
		if !canFallbackToBuiltin(cfg) {
			log.Fatal(err)
		}
		log.Printf("%v。当前使用中枢内置智能体，安装对应 CLI 后重启可恢复", err)
		cfg.Engine, cfg.Bin = engineBuiltin, engineBuiltin
	}
	cfg.localSkills, err = loadLocalSkills(cfg.SkillPaths)
	if err != nil {
		log.Printf("本地技能检查，%v", err)
	}
	return cfg, path
}

func checkBoundIdentity(cfg Config, ident *Identity) error {
	if ident == nil || !ident.IsWorker || ident.ID <= 0 {
		return errors.New("当前凭据没有有效的 AI 员工身份，请核对工作机绑定")
	}
	if cfg.WorkerID > 0 && cfg.WorkerID != ident.ID {
		return fmt.Errorf("本机绑定的是 AI 员工 #%d，中枢识别为 #%d，请核对服务地址和配置文件", cfg.WorkerID, ident.ID)
	}
	return nil
}

func status(args []string) {
	printWorkerStatus("status", args)
}

func printWorkerStatus(command string, args []string) Config {
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	engine := fs.String("engine", "", "覆盖引擎，与 run 一致")
	bin := fs.String("bin", "", "覆盖 CLI 路径，与 run 一致")
	_ = fs.Parse(args)
	cfg, path := loadConfigForRun(*cfgFile, *engine, *bin)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ident, err := newClient(cfg.Server, cfg.Token).Me(ctx)
	cancel()
	if err != nil {
		log.Fatalf("服务端身份校验失败: %v", err)
	}
	if err := checkBoundIdentity(cfg, ident); err != nil {
		log.Fatal(err)
	}
	report := collectCapabilities(cfg)
	fmt.Printf("config=%s\nserver=%s\nworker=#%d %s\nversion=%s\nengine=%s\nmodel_source=%s\nbin=%s\ncaps=%v\n",
		path, cfg.Server, ident.ID, ident.Name, workerVersion(), report.Engine, effectiveModelSource(cfg), report.CLIName, report.Capabilities)
	fmt.Printf("installed_engines=%v（仅检测到程序，未检查本地登录）\n", report.Metadata["installed_engines"])
	return cfg
}

func checkWorkerRuntime(ctx context.Context, cfg Config) (*EngineRuntime, error) {
	if effectiveModelSource(cfg) != modelSourceCentral {
		return nil, nil
	}
	rt, err := newClient(cfg.Server, cfg.Token).Runtime(ctx, cfg.Engine)
	if err != nil {
		return nil, err
	}
	validWire := strings.EqualFold(rt.WireAPI, "responses") ||
		(cfg.Engine == engineBuiltin && strings.EqualFold(rt.WireAPI, "chat_completions"))
	if !strings.EqualFold(rt.Engine, cfg.Engine) || !strings.EqualFold(rt.Source, modelSourceCentral) || !validWire {
		return nil, errors.New("当前工作机引擎与中枢模型通道不匹配，请核对引擎与中枢版本")
	}
	return rt, nil
}

func checkWorkerModels(ctx context.Context, cfg Config) (execution, review *EngineRuntime, err error) {
	execution, err = checkWorkerRuntime(ctx, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("执行模型通道检查失败: %w", err)
	}
	if cfg.Engine == engineBuiltin {
		return execution, execution, nil
	}
	// Local CLI logins do not supply the independent reviewer.
	cfg.Engine = engineBuiltin
	review, err = checkWorkerRuntime(ctx, cfg)
	if err != nil {
		return execution, nil, fmt.Errorf("独立验收通道检查失败，请检查中枢版本和模型配置: %w", err)
	}
	return execution, review, nil
}

func doctor(args []string) {
	cfg := printWorkerStatus("doctor", args)
	if len(cfg.SkillPaths) != len(cfg.localSkills) {
		log.Fatalf("本地技能仅加载 %d/%d，请核对 skill_paths", len(cfg.localSkills), len(cfg.SkillPaths))
	}
	if cfg.Engine != engineBuiltin {
		fmt.Printf("cli: %s ok\n", cfg.Bin)
	}
	if cfg.Engine == workerproto.EngineDSH {
		s, err := startDSH(context.Background(), cfg.Bin, "")
		if err != nil {
			log.Fatal(err)
		}
		s.Kill()
		fmt.Printf("dsh_acp: ok (resume=%t, 未创建会话或检查本地登录)\n", s.caps.Resume != nil)
		if strings.TrimSpace(cfg.DSHModel) != "" {
			fmt.Println("dsh_model: 已指定本地模型，创建或恢复会话时核对可用性")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	execution, review, err := checkWorkerModels(ctx, cfg)
	cancel()
	if err != nil {
		log.Fatal(err)
	}
	if execution != nil {
		fmt.Printf("model_runtime: central (%s via %s)\n", execution.Model, execution.WireAPI)
	} else {
		fmt.Println("model_runtime: local（执行模型由工作机 CLI 选择，未检查本地登录）")
	}
	fmt.Printf("review_runtime: central (%s via %s)\n", review.Model, review.WireAPI)
	fmt.Println("已核对工作机身份和模型通道配置，未领取任务或调用上游模型。")
	fmt.Println("本次自检不发送心跳。请在中枢查看在线状态，已安装系统服务的工作机还可用 nbco-worker service-status 检查进程。")
	fmt.Println("doctor: ok")
}

func workspace(args []string) {
	fs := flag.NewFlagSet("workspace", flag.ExitOnError)
	cfgFile := fs.String("config", "", "配置文件路径（也可用 NBCO_WORKER_CONFIG）")
	_ = fs.Parse(args)
	cfg, path := loadConfigForRun(*cfgFile, "", "")
	home, _ := os.UserHomeDir()
	fmt.Printf("config=%s\nbase_workspace=%s\n", path, filepath.Join(home, "nbco-work"))
	for scope, dir := range cfg.SessionWorkspaces {
		fmt.Printf("%s -> %s\n", scope, dir)
	}
}

func waitForWorkerIdentity(ctx context.Context, cfg Config) *Identity {
	client := newClient(cfg.Server, cfg.Token)
	for {
		ctxMe, cancelMe := context.WithTimeout(ctx, 30*time.Second)
		ident, err := client.Me(ctxMe)
		cancelMe()
		if err == nil {
			if err := checkBoundIdentity(cfg, ident); err != nil {
				log.Fatal(err)
			}
			return ident
		}
		log.Printf("校验 Worker Access Token 失败，10 秒后重试: %v", err)
		select {
		case <-ctx.Done():
			log.Println("启动校验已取消")
			os.Exit(0)
		case <-time.After(10 * time.Second):
		}
	}
}

func saveConfig(path string, cfg Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nbco-config-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmpName, path); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func preBindConfigPath(path string) string { return path + ".prebind" }

// preservePreBindConfig snapshots the complete previous worker configuration
// before a candidate token replaces it. The snapshot survives process loss so
// a later, definitive bind rejection can restore a previously working worker.
func preservePreBindConfig(path string, previous Config, previousExists bool) error {
	backup := preBindConfigPath(path)
	if !previousExists {
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return saveConfig(backup, previous)
}

func restorePreBindConfig(path string) error {
	backup := preBindConfigPath(path)
	previous, err := loadConfig(backup)
	if err == nil {
		if err := saveConfig(path, previous); err != nil {
			return err
		}
		return clearPreBindConfig(path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func clearPreBindConfig(path string) error {
	err := os.Remove(preBindConfigPath(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
