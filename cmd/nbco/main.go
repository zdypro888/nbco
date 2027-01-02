// nbco：单二进制公司运营中枢。
// 一个进程装下全部：Telegram 网关、HTTP API/MCP、AI 引擎、调度器；状态全部落库。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/ai/einoengine"
	"github.com/zdypro888/nbco/ai/embed"
	"github.com/zdypro888/nbco/ai/stt"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/config"
	"github.com/zdypro888/nbco/documentindex"
	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/gateway/httpapi"
	"github.com/zdypro888/nbco/gateway/telegram"
	"github.com/zdypro888/nbco/knowledge"
	"github.com/zdypro888/nbco/maintenance"
	"github.com/zdypro888/nbco/mcptools"
	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/sched"
	"github.com/zdypro888/nbco/semantic"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/vectorstore"
	"github.com/zdypro888/nbco/workerhub"
	"github.com/zdypro888/nbco/workerproto"
)

var version = "dev"

func runtimeVersion() string {
	info, _ := debug.ReadBuildInfo()
	return resolveVersion(version, info)
}

func resolveVersion(linked string, info *debug.BuildInfo) string {
	if linked = strings.TrimSpace(linked); linked != "" && linked != "dev" {
		return linked
	}
	if info == nil {
		return "dev"
	}
	revision := ""
	dirty := false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = strings.TrimSpace(setting.Value)
		case "vcs.modified":
			dirty = setting.Value == "true"
		}
	}
	if revision != "" {
		if len(revision) > 12 {
			revision = revision[:12]
		}
		if dirty {
			revision += "-dirty"
		}
		return revision
	}
	if moduleVersion := strings.TrimSpace(info.Main.Version); moduleVersion != "" && moduleVersion != "(devel)" {
		return moduleVersion
	}
	return "dev"
}

func main() {
	configPath := flag.String("config", "nbco.json", "配置文件路径")
	checkConfig := flag.Bool("check-config", false, "校验配置、凭据引用、数据库连接串和时区后退出，不连接外部服务")
	flag.Parse()
	if err := run(*configPath, *checkConfig); err != nil {
		slog.Error("退出", "err", err)
		os.Exit(1)
	}
}

func run(configPath string, checkConfig bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.SlogLevel()})))
	httpapi.Version = runtimeVersion()
	tz, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return fmt.Errorf("时区 %q: %w", cfg.Timezone, err)
	}

	if checkConfig {
		if _, err := store.ParsePostgresConfig(cfg.PostgresDSN); err != nil {
			return err
		}
		fmt.Println("配置、凭据引用、数据库连接串与时区校验通过。未连接外部服务。")
		return nil
	}

	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		return err
	}
	defer st.Close()
	staleTurnAge := time.Duration(cfg.AI.TurnTimeoutMS)*time.Millisecond + 2*time.Minute
	if count, err := st.FailStaleConversationTurns(ctx, staleTurnAge); err != nil {
		return fmt.Errorf("清理失联对话轮次: %w", err)
	} else if count > 0 {
		slog.Warn("已关闭失联对话轮次，禁止自动重放未知副作用", "count", count)
	}

	provider := ""
	if strings.TrimSpace(cfg.TelegramToken) != "" {
		provider = telegram.Provider
	}
	hub := notify.NewHubWithInbox(st, provider)
	tgGroups := &tools.TelegramGroupHub{}
	eventHub := &tools.EventHub{} // 事件总线后注入容器（bus 依赖 orch，orch 依赖 deps）

	// 语义检索的 embedder（可选）：配了 ai.embed_model 才构建，否则知识检索回退词法。
	embedder, err := embed.New(cfg.AI)
	if err != nil {
		return err
	}
	var semanticService *semantic.Service
	if cfg.Qdrant.Enabled() {
		qdrantStore, err := vectorstore.NewQdrant(vectorstore.QdrantConfig{
			URL: cfg.Qdrant.URL, APIKey: cfg.Qdrant.APIKey,
			CollectionPrefix: cfg.Qdrant.CollectionPrefix,
			TLSRoots:         cfg.Qdrant.TLSRoots,
		})
		if err != nil {
			return err
		}
		defer func() {
			if err := qdrantStore.Close(); err != nil {
				slog.Warn("关闭 Qdrant 客户端失败", "err", err)
			}
		}()
		semanticService = semantic.New(st, embedder, qdrantStore)
		go semanticService.Run(ctx,
			time.Duration(cfg.Qdrant.SyncIntervalSeconds)*time.Second,
			time.Duration(cfg.Qdrant.SyncTimeoutSeconds)*time.Second)
		slog.Info("Qdrant 统一语义索引已配置", "url", cfg.Qdrant.URL, "collection_prefix", cfg.Qdrant.CollectionPrefix)
	}
	kb := knowledge.New(st, embedder, semanticService)
	if embedder != nil {
		slog.Info("语义检索已启用", "embed_model", embedder.Model())
		var knowledgeBackfillMu, messageBackfillMu sync.Mutex
		go runBackfillLoop(ctx, "knowledge", 10*time.Minute, func(ctx context.Context) {
			runBackfillExclusive(&knowledgeBackfillMu, func() { backfillKnowledge(ctx, kb, false) })
		})
		go runBackfillLoop(ctx, "messages", 10*time.Minute, func(ctx context.Context) {
			runBackfillExclusive(&messageBackfillMu, func() { backfillMessages(ctx, kb, false) }) // 情景记忆：只消费未完成标记
		})
		if semanticService != nil {
			go runBackfillLoop(ctx, "semantic_reconciliation", 6*time.Hour, func(ctx context.Context) {
				runBackfillExclusive(&knowledgeBackfillMu, func() { backfillKnowledge(ctx, kb, true) })
				runBackfillExclusive(&messageBackfillMu, func() { backfillMessages(ctx, kb, true) })
			})
		}
	}
	fileIndexer := documentindex.New(st, semanticService, cfg.FileStorePath)
	if fileIndexer.Enabled() {
		go fileIndexer.Run(ctx, 0)
		slog.Info("文件正文后台索引已启用", "file_store_path", cfg.FileStorePath)
	}

	currentModel := func(ctx context.Context) string {
		if model, err := st.GetKV(ctx, store.KVAIModel); err == nil && strings.TrimSpace(model) != "" {
			return strings.TrimSpace(model)
		}
		return strings.TrimSpace(cfg.AI.Model)
	}
	deps := tools.Deps{
		Store:     st,
		FileRoot:  cfg.FileStorePath,
		Notifier:  hub,
		TZ:        tz,
		BrandName: cfg.BrandName,
		Knowledge: kb,
		Semantic:  semanticService,
		Workers:   workerhub.New(),
		WorkerRequiresResponses: func(ctx context.Context) bool {
			return cfg.AI.Provider == config.ProviderOpenAI && workerproto.RequiresResponsesTools(currentModel(ctx))
		},
		AIStreamReasoningDefault: cfg.AI.StreamReasoning,
		PublicBaseURL:            cfg.PublicBaseURL,
		TelegramGroups:           tgGroups,
		Events:                   eventHub,
	}
	if t := cfg.Toolbox; t.Runtime != "" {
		box, err := toolbox.New(ctx, t.Runtime, t.Image)
		if err != nil {
			slog.Warn("隔离运行环境自检失败，代码和浏览器工具未启用", "err", err)
		} else {
			deps.Toolbox = box
			slog.Info("隔离运行环境已就绪", "runtime", t.Runtime, "image", box.String())
		}
	}

	if len(cfg.MCPServers) > 0 {
		catalog := mcptools.Watch(ctx, cfg.MCPServers)
		defer catalog.Close()
		deps.Plugins = catalog.Tools
		deps.Accounts = catalog.Accounts()
	}

	engine, err := buildEngine(ctx, cfg, st)
	if err != nil {
		return err
	}
	deps.SubcallAI = func(ctx context.Context, u *store.User, call tools.SubcallRequest) (string, error) {
		actx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		name := ""
		userID := int64(0)
		if u != nil {
			name = u.Name
			userID = u.ID
		}
		purpose := strings.TrimSpace(call.Purpose)
		if purpose == "" {
			purpose = "internal"
		}
		model := strings.TrimSpace(call.Model)
		if model == "" {
			model = currentModel(actx)
		}
		prompt := call.Prompt
		if name != "" {
			prompt = fmt.Sprintf("调用者：%s\n\n%s", name, prompt)
		}
		res, err := engine.RunTurn(actx, &ai.TurnRequest{
			Mode:            ai.TurnModeOneShot,
			SessionID:       "subcall:" + purpose,
			System:          "你是公司运营系统内部的受控 AI 子调用。只完成指定的单一分析任务，不调用工具，不输出无关解释。",
			UserText:        prompt,
			Model:           model,
			MaxOutputTokens: call.MaxOutputTokens,
			Reasoning:       call.Reasoning,
			JSONOutput:      call.JSONOutput,
		})
		if err != nil {
			return "", err
		}
		if res == nil {
			return "", errors.New("AI 子调用没有返回结果")
		}
		if userID > 0 && (res.Usage.InputTokens > 0 || res.Usage.OutputTokens > 0) {
			if err := st.RecordAIUsage(actx, store.AIUsage{
				UserID: userID, Kind: "subcall_" + purpose, Model: model, Route: "api", Phase: "background",
				InputTokens: res.Usage.InputTokens, OutputTokens: res.Usage.OutputTokens,
			}); err != nil {
				slog.Warn("AI 子调用用量落库失败", "purpose", purpose, "err", err)
			}
		}
		return res.Text, nil
	}

	orch := chat.NewWithDefaultModel(st, engine, deps, tz, cfg.AI.Model, cfg.AI.StreamReasoning, time.Duration(cfg.AI.TurnTimeoutMS)*time.Millisecond)
	go orch.RunMemoryMiner(ctx)

	// AI 催办/周报/事件轮次挂在可用入口渠道上；没有 Telegram 时用 HTTP/API 会话。
	systemChannel := httpapi.Channel
	if provider != "" {
		systemChannel = provider
	}
	// 系统事件总线：领域事件交 AI 分析决定通知与行动（与调度器共用渠道与并发上限）。
	bus := events.New(st, orch, hub, systemChannel, cfg.SchedAIConcurrency)
	eventHub.Set(bus)

	// worker 内置智能体的模型管道：与中枢对话共用模型配置，HTTP 层按 provider
	// 适配 OpenAI 或 Claude/Anthropic 兼容协议。
	llm := httpapi.LLMConfig{
		CodexFirst: cfg.AI.CodexFirst != nil,
		Provider:   cfg.AI.Provider, BaseURL: cfg.AI.BaseURL, APIKey: cfg.AI.APIKey, OpenAIAPI: cfg.AI.OpenAIAPI,
		Model: cfg.AI.Model, MaxTokens: cfg.AI.MaxTokens,
		MaxCompletionTokens: cfg.AI.MaxCompletionTokens, ReasoningEffort: cfg.AI.ReasoningEffort,
		TimeoutMS: cfg.AI.TimeoutMS,
	}
	lifecycle, err := buildMaintenanceRunner(cfg, st, kb, fileIndexer)
	if err != nil {
		return fmt.Errorf("配置数据生命周期维护: %w", err)
	}
	api := httpapi.New(st, orch, deps, bus, llm, cfg.FileStorePath, cfg.WorkerDownloadPath, cfg.TelegramToken, lifecycle)
	api.UseTelegramAdmins(len(cfg.Superadmins) > 0)
	if err := api.EnableIHTML(); err != nil {
		return fmt.Errorf("启用 ihtml 动态工作台: %w", err)
	}
	defer func() {
		if err := api.Close(); err != nil {
			slog.Warn("关闭 ihtml 动态工作台失败", "err", err)
		}
	}()
	slog.Info("ihtml 动态工作台已启用", "path", "/ui/", "agent", "shared-eino")

	var tg *telegram.Gateway
	if strings.TrimSpace(cfg.TelegramToken) != "" {
		var err error
		sttClient := stt.New(cfg.AI) // 未配置 stt_model 时为 nil，语音消息提示改用文字
		if sttClient != nil {
			slog.Info("语音转写已启用", "stt_model", cfg.AI.STTModel)
		}
		tg, err = telegram.New(cfg.TelegramToken, cfg.TelegramAPIURL, cfg.TelegramWebhookURL, st, orch, bus, cfg.Superadmins, cfg.AI.Model, cfg.AI.BaseURL, cfg.AI.APIKey, sttClient, cfg.FileStorePath, cfg.PublicBaseURL, cfg.BrandName, tz, telegram.WithModelProvider(cfg.AI.Provider))
		if err != nil {
			return err
		}
		if tg.WebhookEnabled() {
			if err := api.SetTelegramWebhook(tg.WebhookPath(), tg.WebhookHandler()); err != nil {
				return fmt.Errorf("挂载 Telegram webhook: %w", err)
			}
		}
		hub.Set(tg)
		tgGroups.Set(tg)
	} else {
		slog.Info("未配置 telegram_token，网页成员使用站内通知")
	}
	scheduler := sched.New(st, hub, orch, bus, systemChannel, tz, *cfg.DailySummaryHour, cfg.SchedAIConcurrency)
	scheduler.SetWorkspaceURL(cfg.PublicBaseURL)
	if tg != nil {
		scheduler.SetReminderFilter(tg.SuppressBlockedReminder)
	}

	scheme := "http"
	if strings.TrimSpace(cfg.TLSCertFile) != "" {
		scheme = "https"
	}
	slog.Info("nbco 启动", "version", httpapi.Version, "engine", engine.Name(), "listen", cfg.Listen, "scheme", scheme, "tz", tz.String())

	errCh := make(chan error, 2)
	go func() { errCh <- api.Serve(ctx, cfg.Listen, cfg.TLSCertFile, cfg.TLSKeyFile) }()
	go bus.Run(ctx)
	go scheduler.Run(ctx)
	go lifecycle.Run(ctx)
	if tg != nil {
		go tg.Run(ctx)
	}

	select {
	case <-ctx.Done():
		slog.Info("收到退出信号，正在关停")
		return nil
	case err := <-errCh:
		return err
	}
}

func buildMaintenanceRunner(cfg *config.Config, st *store.Store, kb *knowledge.Service, fileIndexer *documentindex.Service) (*maintenance.Runner, error) {
	retention := cfg.Maintenance
	jobs := []maintenance.Job{
		{
			Name: "database.credentials", Class: maintenance.ClassEphemeral,
			Description: "回收过期审批、Token 换发明文、一次性工具结果和 Worker 绑定码",
			Interval:    10 * time.Minute, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context, now time.Time, dryRun bool) (maintenance.Result, error) {
				result, err := st.MaintainCredentials(ctx, now, dryRun)
				return maintenance.Result{Inspected: result.Inspected, Reclaimed: result.Reclaimed, Details: result.Details}, err
			},
		},
		{
			Name: "database.operational_retention", Class: maintenance.ClassEphemeral,
			Description: "按状态和保留期回收终态投递、传输、快照、旧 Agent 运行载荷与维护账本",
			Interval:    24 * time.Hour, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context, now time.Time, dryRun bool) (maintenance.Result, error) {
				result, err := st.MaintainRetainedOperationalData(ctx, now,
					time.Duration(retention.ReceiptRetentionDays)*24*time.Hour,
					time.Duration(retention.TelegramRetentionDays)*24*time.Hour,
					time.Duration(retention.RuntimeRetentionDays)*24*time.Hour,
					time.Duration(retention.SnapshotRetentionDays)*24*time.Hour,
					time.Duration(retention.RunRetentionDays)*24*time.Hour,
					dryRun,
				)
				return maintenance.Result{Inspected: result.Inspected, Reclaimed: result.Reclaimed, Details: result.Details}, err
			},
		},
		maintenance.FileBlobJob(cfg.FileStorePath,
			time.Duration(retention.FileBlobGraceHours)*time.Hour, 6*time.Hour, st.FileStoragePaths),
		{
			Name: "semantic.orphan_vectors", Class: maintenance.ClassDerived,
			Description: "按知识、聊天消息和文件分块的 PostgreSQL 稳定 ID 清单对账 Qdrant",
			Interval:    6 * time.Hour, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context, _ time.Time, dryRun bool) (maintenance.Result, error) {
				details := map[string]int64{}
				var errs []error
				var count int
				var err error
				if dryRun {
					count, err = kb.InspectKnowledgeIndex(ctx)
				} else {
					count, err = kb.CleanupKnowledgeIndexDetailed(ctx)
				}
				details["knowledge"] = int64(count)
				errs = append(errs, err)
				if dryRun {
					count, err = kb.InspectMessageIndex(ctx)
				} else {
					count, err = kb.CleanupMessageIndexDetailed(ctx)
				}
				details["chat_messages"] = int64(count)
				errs = append(errs, err)
				if dryRun {
					count, err = fileIndexer.InspectVectorIndex(ctx)
				} else {
					count, err = fileIndexer.CleanupVectorIndex(ctx)
				}
				details["file_chunks"] = int64(count)
				errs = append(errs, err)
				total := details["knowledge"] + details["chat_messages"] + details["file_chunks"]
				result := maintenance.Result{Inspected: total, Details: details}
				if !dryRun {
					result.Reclaimed = total
				}
				return result, errors.Join(errs...)
			},
		},
	}
	return maintenance.New(maintenance.NewPostgresLedger(st.Pool()), retention.IsEnabled(), jobs...)
}

// buildEngine keeps Eino in charge of the tool loop, including when a
// private chat uses Codex as an isolated model. PTY jobs stay on workers.
func buildEngine(ctx context.Context, cfg *config.Config, st *store.Store) (ai.Engine, error) {
	if cfg.AI.Engine == config.EngineEino {
		eng, err := einoengine.New(ctx, cfg.AI,
			einoengine.WithRuntimeStore(einoengine.NewPostgresRuntimeStore(st.Pool())))
		return eng, err
	}
	return nil, fmt.Errorf("不支持的 ai.engine: %q（中枢只支持 eino；CLI 自动干活请用 nbco-worker 交互式 PTY）", cfg.AI.Engine)
}

// runBackfillLoop 启动即执行，随后周期重扫。异步嵌入在洪峰时会主动丢弃
// 请求以保护主链路，周期回填保证这些记录无需重启也能最终补齐。
func runBackfillLoop(ctx context.Context, name string, interval time.Duration, run func(context.Context)) {
	if interval <= 0 || run == nil {
		return
	}
	for ctx.Err() == nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("embedding 回填 panic 已恢复", "kind", name, "panic", r)
				}
			}()
			run(ctx)
		}()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func runBackfillExclusive(mu *sync.Mutex, run func()) {
	mu.Lock()
	defer mu.Unlock()
	run()
}

// backfillKnowledge 分批给存量知识补 embedding（首次启用语义检索、换模型或
// 热路径限流漏嵌入时）。
// 收敛与防死循环：探测/DB 出错即停；用 id 游标扫描整库，单条内容失败只跳过
// 本轮，不挡住后续知识；拉不满一批即停（已扫完）；批间小憩，不打爆本地服务。
func backfillKnowledge(ctx context.Context, kb *knowledge.Service, reconcile bool) {
	const batch = 64
	total := 0
	complete := false
	var cursor int64
	for ctx.Err() == nil {
		var res knowledge.BackfillResult
		var err error
		if reconcile {
			res, err = kb.ReconcileKnowledge(ctx, batch, cursor)
		} else {
			res, err = kb.Backfill(ctx, batch, cursor)
		}
		if err != nil {
			slog.Warn("知识 embedding 本轮回填中止（服务不可用，稍后重试）", "err", err)
			break
		}
		total += res.Embedded
		if res.LastID > cursor {
			cursor = res.LastID
		}
		if res.Attempted == 0 || !res.HasMore {
			complete = true
			break // 已扫完
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second): // 批间小憩
		}
	}
	if total > 0 {
		slog.Info("知识 embedding 回填完成", "count", total)
	}
	if complete {
		if err := kb.ClearLegacyKnowledgeVectors(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("知识 PostgreSQL 旧向量清理失败", "err", err)
		}
	}
}

// backfillMessages 给存量会话消息补 embedding（情景记忆），节奏同知识回填。
func backfillMessages(ctx context.Context, kb *knowledge.Service, reconcile bool) {
	const batch = 64
	total := 0
	complete := false
	var cursor int64
	for ctx.Err() == nil {
		var res knowledge.BackfillResult
		var err error
		if reconcile {
			res, err = kb.ReconcileMessages(ctx, batch, cursor)
		} else {
			res, err = kb.BackfillMessages(ctx, batch, cursor)
		}
		if err != nil {
			slog.Warn("消息 embedding 本轮回填中止（服务不可用，稍后重试）", "err", err)
			break
		}
		total += res.Embedded
		if res.LastID > cursor {
			cursor = res.LastID
		}
		if res.Attempted == 0 || !res.HasMore {
			complete = true
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	if total > 0 {
		slog.Info("消息 embedding 回填完成", "count", total)
	}
	if complete {
		if err := kb.ClearLegacyMessageVectors(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("消息 PostgreSQL 旧向量清理失败", "err", err)
		}
	}
}
