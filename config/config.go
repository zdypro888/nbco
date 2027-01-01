// Package config 加载 nbco.json 配置。
//
// 配置原则：进程完全无状态，所有运行状态落库；配置只描述外部依赖与开关。
package config

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zdypro888/nbco/branding"
	"github.com/zdypro888/nbco/textfmt"
)

var (
	mcpServerNameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	permissionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	embedRevisionRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// AI 引擎类型。
const (
	EngineEino = "eino" // Eino ADK 始终负责编排和工具审批。
)

// eino 引擎的模型 provider。
const (
	ProviderClaude = "claude"
	ProviderOpenAI = "openai"
)

const (
	TelegramUpdateAuto    = "auto"
	TelegramUpdateWebhook = "webhook"
	TelegramUpdatePolling = "polling"
)

// CodexFirstConfig binds one local ChatGPT login to one NBCO identity.
// A missing section keeps the API-only default. No login material lives here.
type CodexFirstConfig struct {
	UserID int64  `json:"user_id"`
	Binary string `json:"binary"`
}

func (p CodexFirstConfig) Validate(provider string) error {
	if provider != ProviderOpenAI {
		return errors.New("ai.codex_first 需要 OpenAI 兼容的备用 API")
	}
	if p.UserID <= 0 {
		return errors.New("ai.codex_first.user_id 必须是登录账号持有人的 NBCO 用户 ID")
	}
	if !filepath.IsAbs(p.Binary) || strings.ContainsAny(p.Binary, "\x00\r\n") {
		return errors.New("ai.codex_first.binary 需要本机可执行文件的绝对路径")
	}
	return nil
}

// AIConfig AI 引擎配置。
type AIConfig struct {
	Engine     string            `json:"engine"`               // 仅支持 eino；CLI 自动执行走 nbco-worker 交互式 PTY
	Provider   string            `json:"provider"`             // eino: claude | openai
	OpenAIAPI  string            `json:"openai_api,omitempty"` // empty/auto | chat_completions | responses
	APIKey     string            `json:"api_key"`              // eino 引擎用
	BaseURL    string            `json:"base_url"`             // 可选，自建网关
	Model      string            `json:"model"`                // 模型名，必填（eino）
	CodexFirst *CodexFirstConfig `json:"codex_first,omitempty"`
	MaxTokens  int               `json:"max_tokens"` // 默认 4096
	// MaxCompletionTokens 是 OpenAI 兼容 reasoning 模型的原生输出预算，包含可见正文
	// 与推理 token。为空时保留 max_tokens 行为，避免破坏只兼容 max_tokens 的网关。
	MaxCompletionTokens int     `json:"max_completion_tokens"`
	ReasoningEffort     string  `json:"reasoning_effort"` // OpenAI reasoning_effort: none | low | medium | high | xhigh | max
	Temperature         float32 `json:"temperature"`
	TimeoutMS           int     `json:"timeout_ms"` // 单次模型 API 请求超时，默认 300000ms
	// TurnTimeoutMS caps one complete user turn, including routing, tool loops,
	// retries and time spent waiting behind the same user's previous turn.
	TurnTimeoutMS int `json:"turn_timeout_ms"` // 默认 600000ms，最大 1800000ms
	// MaxTurns is Eino DeepAgent's model-generation lifecycle limit. It is not
	// a tool-call quota: one generation may issue multiple parallel calls and
	// the same tool may be used repeatedly when the task requires it.
	MaxTurns int `json:"max_turns"` // 默认 64
	// Eino 原生 summarization 的触发阈值。任一阈值达到即压缩 agent 上下文；
	// 与产品聊天记录分离，不删除审计历史。
	SummarizeAfterTokens   int `json:"summarize_after_tokens"`   // 默认 24000
	SummarizeAfterMessages int `json:"summarize_after_messages"` // 默认 80
	// StreamReasoning 控制流式阶段是否把模型推理内容展示给用户；默认 false。
	StreamReasoning bool `json:"stream_reasoning"`
	// 语义检索的 embedding 配置（可选）。EmbedModel 空=不启用，知识检索回退词法。
	// EmbedBaseURL / EmbedAPIKey 空时回退 BaseURL / APIKey（同一 OpenAI 兼容网关
	// 常同时提供 chat 与 embeddings）。指向你的本地 embedding 服务即可激活。
	EmbedModel   string `json:"embed_model"`
	EmbedBaseURL string `json:"embed_base_url"`
	EmbedAPIKey  string `json:"embed_api_key"`
	// EmbedRevision identifies runtime settings that a short output probe cannot
	// detect, such as context length or pooling policy. Changing it rebuilds the
	// external semantic collection without changing the provider model name.
	EmbedRevision string `json:"embed_revision"`
	// 语音转写配置（可选，OpenAI 兼容 /audio/transcriptions，如本地 whisper）。
	// STTModel 空=不启用，Telegram 语音消息会提示改用文字。
	// STTBaseURL / STTAPIKey 空时回退 BaseURL / APIKey。
	STTModel   string `json:"stt_model"`
	STTBaseURL string `json:"stt_base_url"`
	STTAPIKey  string `json:"stt_api_key"`
}

// MCPServer 外接 MCP 工具服务（Streamable HTTP）。
// 其工具经统一权限与审计层并入工具集，各引擎通吃；默认仅超管可用且不进入群共享会话。
type MCPServer struct {
	UserID            int64             `json:"user_id,omitempty"` // 非零时限该员工本人确认和使用
	AccountLabel      string            `json:"account_label,omitempty"`
	AccessDescription string            `json:"access_description,omitempty"`
	Name              string            `json:"name"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`         // 可选，如 Authorization
	RequiredAction    string            `json:"required_action"` // 默认 superadmin；可填主动权限名
	AllowInGroups     bool              `json:"allow_in_groups"` // 仅明确确认无敏感影响时开启
	Tools             MCPToolPolicies   `json:"tools,omitzero"`  // 原名到 read/write/execute 的白名单，省略兼容原配置
}

type MCPToolPolicies map[string]string

func (p *MCPToolPolicies) UnmarshalJSON(data []byte) error {
	var policies map[string]string
	if err := json.Unmarshal(data, &policies); err != nil || policies == nil {
		return errors.New("mcp_servers[].tools 需要工具名到 read、write 或 execute 的映射")
	}
	*p = policies
	return nil
}

// QdrantConfig 配置可重建的语义索引。业务事实仍在 PostgreSQL；URL 为空时
// 不启用 Qdrant，并保留原有 PostgreSQL 向量/词法兼容路径。
type QdrantConfig struct {
	// URL 是 Qdrant gRPC 地址，默认端口为 6334，例如 https://127.0.0.1:6334。
	URL string `json:"url"`
	// APIKey 可为空（仅限回环网络）；远程或共享网络必须配置。
	APIKey string `json:"api_key"`
	// TLSCAFile 只影响 Qdrant。未提供时 HTTPS 使用系统根证书。
	TLSCAFile string         `json:"tls_ca_file,omitempty"`
	TLSRoots  *x509.CertPool `json:"-"`
	// CollectionPrefix 是物理 collection 前缀；模型和维度哈希会自动追加。
	CollectionPrefix string `json:"collection_prefix"`
	// SyncIntervalSeconds 是结构化数据与删除记录的周期对账间隔。
	SyncIntervalSeconds int `json:"sync_interval_seconds"`
	// SyncTimeoutSeconds 是单轮完整对账的最长运行时间。大数据集或本地
	// CPU embedding 需要比普通 HTTP 请求更长的预算。
	SyncTimeoutSeconds int `json:"sync_timeout_seconds"`
}

func (c QdrantConfig) Enabled() bool { return strings.TrimSpace(c.URL) != "" }

// MaintenanceConfig controls deterministic lifecycle maintenance. It never
// authorizes semantic deletion of business or audit facts.
type MaintenanceConfig struct {
	Enabled               *bool `json:"enabled"`
	ReceiptRetentionDays  int   `json:"receipt_retention_days"`
	TelegramRetentionDays int   `json:"telegram_retention_days"`
	RuntimeRetentionDays  int   `json:"runtime_retention_days"`
	SnapshotRetentionDays int   `json:"snapshot_retention_days"`
	RunRetentionDays      int   `json:"run_retention_days"`
	FileBlobGraceHours    int   `json:"file_blob_grace_hours"`
}

// ToolboxConfig opts into a pre-built operator-managed image. Empty disables
// local execution. Never infer a Docker socket or create a host shell.
type ToolboxConfig struct {
	Runtime string `json:"runtime"`
	Image   string `json:"image"`
}

func (c MaintenanceConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// Config 全量配置。
type Config struct {
	// BrandName 是当前实例面向用户的显示名称。内部协议、二进制和数据库键
	// 继续使用稳定的 nbco 标识，不随品牌变化。
	BrandName     string `json:"brand_name"`
	TelegramToken string `json:"telegram_token"`
	// TelegramAPIURL 可指向本机 telegram-bot-api；为空使用 Telegram 云端。
	// 本机服务可突破云端 20MB 下载限制。
	TelegramAPIURL string `json:"telegram_api_url"`
	// TelegramUpdateMode 默认 auto：有 HTTPS public_base_url 时使用持久化
	// webhook，否则回退长轮询。polling 可显式用于无公网回调的环境。
	TelegramUpdateMode string `json:"telegram_update_mode"`
	// TelegramWebhookURL 通常由 public_base_url 自动生成；多层反代或自定义
	// 路径时可显式配置完整 HTTPS URL。
	TelegramWebhookURL string  `json:"telegram_webhook_url"`
	Superadmins        []int64 `json:"superadmins"`
	PostgresDSN        string  `json:"postgres_dsn"`
	Listen             string  `json:"listen"`    // MCP/HTTP 监听地址，默认 127.0.0.1:8900
	LogLevel           string  `json:"log_level"` // debug | info | warn | error，默认 info
	FileStorePath      string  `json:"file_store_path"`
	// WorkerDownloadPath 保存 nbco-worker 多平台发行二进制；为空默认 downloads。
	WorkerDownloadPath string `json:"worker_download_path"`
	TLSCertFile        string `json:"tls_cert_file"` // 可选；配置后 HTTP 服务改用 HTTPS
	TLSKeyFile         string `json:"tls_key_file"`  // 可选；PEM bundle 可与 tls_cert_file 指向同一文件
	// PublicBaseURL 对外基地址（如 https://nbco.example.com）：worker 安装指引等面向
	// 用户的文案用它拼真实地址；为空时文案用占位符。也保留给外部回调集成。
	PublicBaseURL string            `json:"public_base_url"`
	AI            AIConfig          `json:"ai"`
	Qdrant        QdrantConfig      `json:"qdrant"`
	Maintenance   MaintenanceConfig `json:"maintenance"`
	Toolbox       ToolboxConfig     `json:"toolbox"`
	// MCPServers 外接 MCP 工具服务列表（可选）。
	MCPServers []MCPServer `json:"mcp_servers"`
	// DailySummaryHour 每日待办汇总的本地小时（0-23），-1 关闭。默认 9。
	DailySummaryHour *int   `json:"daily_summary_hour"`
	Timezone         string `json:"timezone"` // IANA 时区，默认 Asia/Shanghai
	// SchedAIConcurrency 调度器同时进行的 AI 轮次上限（催办/周报/定时 AI 推送）。
	// 每轮 AI 都要调一次模型 API，此上限防止「早安问候推给全体」时几百轮并发打爆
	// 后端网关。默认 4；设小更省、更慢，设大更快、更吃后端。
	SchedAIConcurrency int `json:"sched_ai_concurrency"`
}

// Load 从文件读取并校验配置。
func Load(path string) (*Config, error) {
	return load(path, readCredentials)
}

func load(path string, credentials func() ([]byte, error)) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("找不到配置 %s。首次使用请参考 README 的快速启动，或从 nbco.json.example 创建配置，再用 -config 指定路径。%w", path, err)
		}
		return nil, fmt.Errorf("读取配置 %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			// Show the position, never a line of configuration or a token.
			prefix := data[:max(0, syntax.Offset-1)]
			line := 1 + bytes.Count(prefix, []byte{'\n'})
			column := 1 + utf8.RuneCount(prefix[bytes.LastIndexByte(prefix, '\n')+1:])
			return nil, fmt.Errorf("配置 %s 第 %d 行第 %d 列附近的 JSON 格式有误，请检查引号、逗号和括号", path, line, column)
		}
		var mismatch *json.UnmarshalTypeError
		if errors.As(err, &mismatch) && mismatch.Field != "" {
			return nil, fmt.Errorf("配置 %s 中 %s 的类型有误，需要 %v", path, mismatch.Field, mismatch.Type)
		}
		return nil, fmt.Errorf("解析配置 %s: %w", path, err)
	}
	if err := cfg.resolveCredentials(credentials); err != nil {
		return nil, fmt.Errorf("配置 %s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("配置 %s: %w", path, err)
	}
	if err := cfg.Qdrant.loadTLS(); err != nil {
		return nil, fmt.Errorf("配置 %s: %w", path, err)
	}
	return &cfg, nil
}

// Resolve trust once during config loading, including offline -check-config.
// A private issuer must never become trusted by the other HTTP clients.
func (q *QdrantConfig) loadTLS() error {
	q.TLSCAFile = strings.TrimSpace(q.TLSCAFile)
	if q.TLSCAFile == "" {
		return nil
	}
	if !strings.HasPrefix(strings.ToLower(q.URL), "https://") {
		return errors.New("qdrant.tls_ca_file 需要 HTTPS 格式的 qdrant.url")
	}
	data, err := os.ReadFile(q.TLSCAFile)
	if err != nil {
		return fmt.Errorf("无法读取 qdrant.tls_ca_file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return errors.New("qdrant.tls_ca_file 未包含有效的 PEM 证书")
	}
	q.TLSRoots = roots
	return nil
}

func (c *Config) applyDefaults() {
	c.BrandName = branding.Name(c.BrandName)
	c.Listen = strings.TrimSpace(c.Listen)
	c.AI.Model = strings.TrimSpace(c.AI.Model)
	c.AI.BaseURL = strings.TrimSpace(c.AI.BaseURL)
	c.AI.EmbedBaseURL = strings.TrimSpace(c.AI.EmbedBaseURL)
	c.AI.STTBaseURL = strings.TrimSpace(c.AI.STTBaseURL)
	c.TelegramAPIURL = strings.TrimRight(strings.TrimSpace(c.TelegramAPIURL), "/")
	c.PublicBaseURL = strings.TrimRight(strings.TrimSpace(c.PublicBaseURL), "/")
	c.TelegramUpdateMode = strings.ToLower(strings.TrimSpace(c.TelegramUpdateMode))
	if c.TelegramUpdateMode == "" {
		c.TelegramUpdateMode = TelegramUpdateAuto
	}
	c.TelegramWebhookURL = strings.TrimSpace(c.TelegramWebhookURL)
	if (c.TelegramUpdateMode == TelegramUpdateAuto || c.TelegramUpdateMode == TelegramUpdateWebhook) &&
		c.TelegramWebhookURL == "" && strings.TrimSpace(c.TelegramToken) != "" {
		if publicURL, err := url.Parse(c.PublicBaseURL); err == nil && publicURL.Scheme == "https" && publicURL.Host != "" {
			c.TelegramWebhookURL = c.PublicBaseURL + "/api/telegram/webhook"
		}
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8900"
	}
	if c.Timezone == "" {
		c.Timezone = "Asia/Shanghai"
	}
	if c.DailySummaryHour == nil {
		h := 9
		c.DailySummaryHour = &h
	}
	if c.SchedAIConcurrency <= 0 {
		c.SchedAIConcurrency = 4
	}
	if c.AI.Engine == "" {
		c.AI.Engine = EngineEino
	}
	if c.AI.Provider == "" {
		c.AI.Provider = ProviderClaude
	}
	if c.AI.MaxTokens <= 0 {
		c.AI.MaxTokens = 4096
	}
	if c.AI.TimeoutMS <= 0 {
		c.AI.TimeoutMS = 300000
	}
	if c.AI.TurnTimeoutMS <= 0 {
		c.AI.TurnTimeoutMS = 600000
	}
	if c.AI.MaxTurns <= 0 {
		c.AI.MaxTurns = 64
	}
	if c.AI.SummarizeAfterTokens <= 0 {
		c.AI.SummarizeAfterTokens = 24000
	}
	if c.AI.SummarizeAfterMessages <= 0 {
		c.AI.SummarizeAfterMessages = 80
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	if c.FileStorePath == "" {
		c.FileStorePath = "files"
	}
	if c.WorkerDownloadPath == "" {
		c.WorkerDownloadPath = "downloads"
	}
	if c.Qdrant.Enabled() {
		c.Qdrant.URL = strings.TrimRight(strings.TrimSpace(c.Qdrant.URL), "/")
		if strings.TrimSpace(c.Qdrant.CollectionPrefix) == "" {
			c.Qdrant.CollectionPrefix = "nbco_semantic"
		}
		if c.Qdrant.SyncIntervalSeconds <= 0 {
			c.Qdrant.SyncIntervalSeconds = 120
		}
		if c.Qdrant.SyncTimeoutSeconds <= 0 {
			c.Qdrant.SyncTimeoutSeconds = 3600
		}
	}
	if c.Maintenance.ReceiptRetentionDays <= 0 {
		c.Maintenance.ReceiptRetentionDays = 90
	}
	if c.Maintenance.TelegramRetentionDays <= 0 {
		c.Maintenance.TelegramRetentionDays = 30
	}
	if c.Maintenance.RuntimeRetentionDays <= 0 {
		c.Maintenance.RuntimeRetentionDays = 30
	}
	if c.Maintenance.SnapshotRetentionDays <= 0 {
		c.Maintenance.SnapshotRetentionDays = 365
	}
	if c.Maintenance.RunRetentionDays <= 0 {
		c.Maintenance.RunRetentionDays = 365
	}
	if c.Maintenance.FileBlobGraceHours <= 0 {
		c.Maintenance.FileBlobGraceHours = 24
	}
	for i := range c.MCPServers {
		c.MCPServers[i].RequiredAction = strings.TrimSpace(c.MCPServers[i].RequiredAction)
		if c.MCPServers[i].RequiredAction == "" {
			// 外部工具的能力无法由 nbco 静态证明，默认采取最小权限。
			c.MCPServers[i].RequiredAction = "superadmin"
		}
	}
}

// SlogLevel 配置的日志级别（Load 已校验合法性）。
func (c *Config) SlogLevel() slog.Level {
	switch c.LogLevel {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func (c *Config) validate() error {
	var errs []error
	if t := c.Toolbox; t != (ToolboxConfig{}) {
		if (t.Runtime != "docker" && t.Runtime != "podman") || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,255}$`).MatchString(t.Image) {
			errs = append(errs, errors.New("toolbox 必须同时指定 runtime (docker/podman) 和本地 image"))
		}
	}
	if utf8.RuneCountInString(c.BrandName) > 48 || strings.IndexFunc(c.BrandName, invalidBrandRune) >= 0 {
		errs = append(errs, errors.New("brand_name 必须是安全的单行显示名称，最长 48 个字符且不能包含控制字符"))
	}
	// telegram_token 可留空：此时不启动 Telegram 网关，HTTP/API/MCP/worker 仍可用。
	// superadmins 可留空：启用 Telegram 时，全新系统里第一个发 /superadmin 的人自动成为超管。
	if strings.TrimSpace(c.TelegramToken) != "" {
		for _, id := range c.Superadmins {
			if id <= 0 {
				errs = append(errs, errors.New("superadmins 仅支持正整数 Telegram 用户 ID"))
				break
			}
		}
	}
	if strings.TrimSpace(c.PostgresDSN) == "" {
		errs = append(errs, errors.New("postgres_dsn 必填"))
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil || port == "" || strings.ContainsAny(host, "/ \r\n\t") {
		errs = append(errs, errors.New("listen 应包含监听地址和端口，例如 127.0.0.1:8900"))
	} else if _, err := net.LookupPort("tcp", port); err != nil {
		errs = append(errs, errors.New("listen 的端口无效，请检查端口号"))
	}
	if h := c.DailySummaryHour; h != nil && (*h < -1 || *h > 23) {
		errs = append(errs, errors.New("daily_summary_hour 应为 0 到 23 的整点，设置 -1 可关闭"))
	}
	if c.TelegramAPIURL != "" {
		parsed, err := url.Parse(c.TelegramAPIURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.RawQuery != "" || parsed.Fragment != "" {
			errs = append(errs, errors.New("telegram_api_url 必须是无查询参数的 http/https 基地址"))
		}
	}
	if c.PublicBaseURL != "" {
		parsed, err := url.Parse(c.PublicBaseURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			errs = append(errs, errors.New("public_base_url 必须是无凭据和查询参数的 http/https 基地址"))
		}
	}
	switch c.TelegramUpdateMode {
	case TelegramUpdateAuto:
	case TelegramUpdateWebhook:
		if c.TelegramWebhookURL == "" {
			errs = append(errs, errors.New("telegram_update_mode=webhook 时必须配置 telegram_webhook_url 或 HTTPS public_base_url"))
		}
	case TelegramUpdatePolling:
		if c.TelegramWebhookURL != "" {
			errs = append(errs, errors.New("telegram_update_mode=polling 不能同时配置 telegram_webhook_url"))
		}
	default:
		errs = append(errs, fmt.Errorf("telegram_update_mode 不支持: %q", c.TelegramUpdateMode))
	}
	if c.TelegramWebhookURL != "" {
		parsed, err := url.Parse(c.TelegramWebhookURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path == "" || parsed.Path == "/" {
			errs = append(errs, errors.New("telegram_webhook_url 必须是带非根路径、无凭据和查询参数的完整 HTTPS URL"))
		}
	}
	if (strings.TrimSpace(c.TLSCertFile) == "") != (strings.TrimSpace(c.TLSKeyFile) == "") {
		errs = append(errs, errors.New("tls_cert_file 与 tls_key_file 必须同时配置"))
	}
	if c.Qdrant.Enabled() {
		parsed, err := url.Parse(c.Qdrant.URL)
		if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
			errs = append(errs, errors.New("qdrant.url 必须是无凭据、路径和查询参数的 http/https gRPC 地址"))
		}
		if strings.TrimSpace(c.AI.EmbedModel) == "" {
			errs = append(errs, errors.New("启用 qdrant 时必须配置 ai.embed_model"))
		}
		if c.Qdrant.SyncIntervalSeconds < 30 || c.Qdrant.SyncIntervalSeconds > 86400 {
			errs = append(errs, errors.New("qdrant.sync_interval_seconds 必须在 30 到 86400 之间"))
		}
		if c.Qdrant.SyncTimeoutSeconds < 600 || c.Qdrant.SyncTimeoutSeconds > 86400 {
			errs = append(errs, errors.New("qdrant.sync_timeout_seconds 必须在 600 到 86400 之间"))
		}
		if !mcpServerNameRE.MatchString(c.Qdrant.CollectionPrefix) {
			errs = append(errs, errors.New("qdrant.collection_prefix 只能使用字母、数字、下划线和连字符，且最长 64 字符"))
		}
	}
	for field, value := range map[string]int{
		"receipt_retention_days":  c.Maintenance.ReceiptRetentionDays,
		"telegram_retention_days": c.Maintenance.TelegramRetentionDays,
		"runtime_retention_days":  c.Maintenance.RuntimeRetentionDays,
		"snapshot_retention_days": c.Maintenance.SnapshotRetentionDays,
		"run_retention_days":      c.Maintenance.RunRetentionDays,
	} {
		if value < 1 || value > 3650 {
			errs = append(errs, fmt.Errorf("maintenance.%s 必须在 1 到 3650 之间", field))
		}
	}
	if c.Maintenance.FileBlobGraceHours < 1 || c.Maintenance.FileBlobGraceHours > 720 {
		errs = append(errs, errors.New("maintenance.file_blob_grace_hours 必须在 1 到 720 之间"))
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("log_level 不支持: %q", c.LogLevel))
	}
	switch c.AI.Engine {
	case EngineEino:
		if p := c.AI.CodexFirst; p != nil {
			if err := p.Validate(c.AI.Provider); err != nil {
				errs = append(errs, err)
			}
		}
		if strings.TrimSpace(c.AI.APIKey) == "" {
			errs = append(errs, errors.New("ai.api_key 必填（eino 引擎）"))
		}
		if strings.TrimSpace(c.AI.Model) == "" {
			errs = append(errs, errors.New("ai.model 必填，请填写服务商提供的对话模型 ID"))
		}
		for _, endpoint := range []struct {
			field, value string
			enabled      bool
		}{
			{"ai.base_url", c.AI.BaseURL, true},
			{"ai.embed_base_url", c.AI.EmbedBaseURL, strings.TrimSpace(c.AI.EmbedModel) != ""},
			{"ai.stt_base_url", c.AI.STTBaseURL, strings.TrimSpace(c.AI.STTModel) != ""},
		} {
			if !endpoint.enabled || endpoint.value == "" {
				continue
			}
			u, err := url.Parse(endpoint.value)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
				errs = append(errs, fmt.Errorf("%s 需要完整的 HTTP 或 HTTPS 地址，请勿在地址中填写用户名和密码", endpoint.field))
			}
		}
		if c.AI.MaxTurns < 2 {
			errs = append(errs, errors.New("ai.max_turns 至少为 2（DeepAgent 需保留最终答复迭代）"))
		}
		if c.AI.SummarizeAfterTokens < 4096 {
			errs = append(errs, errors.New("ai.summarize_after_tokens 至少为 4096"))
		}
		if c.AI.SummarizeAfterMessages < 20 {
			errs = append(errs, errors.New("ai.summarize_after_messages 至少为 20"))
		}
		if c.AI.TurnTimeoutMS < 30000 || c.AI.TurnTimeoutMS > 1800000 {
			errs = append(errs, errors.New("ai.turn_timeout_ms 必须在 30000 到 1800000 之间"))
		}
		if c.AI.Provider != ProviderClaude && c.AI.Provider != ProviderOpenAI {
			errs = append(errs, fmt.Errorf("ai.provider 不支持: %q", c.AI.Provider))
		}
		c.AI.OpenAIAPI = strings.ToLower(strings.TrimSpace(c.AI.OpenAIAPI))
		switch c.AI.OpenAIAPI {
		case "", "auto", "chat_completions", "responses":
		default:
			errs = append(errs, fmt.Errorf("ai.openai_api 不支持: %q", c.AI.OpenAIAPI))
		}
		if c.AI.OpenAIAPI != "" && c.AI.Provider != ProviderOpenAI {
			errs = append(errs, errors.New("ai.openai_api 仅适用于 provider=openai"))
		}
		switch strings.ToLower(strings.TrimSpace(c.AI.ReasoningEffort)) {
		case "", "none", "low", "medium", "high", "xhigh", "max":
			c.AI.ReasoningEffort = strings.ToLower(strings.TrimSpace(c.AI.ReasoningEffort))
		default:
			errs = append(errs, fmt.Errorf("ai.reasoning_effort 不支持: %q", c.AI.ReasoningEffort))
		}
		if strings.TrimSpace(c.AI.EmbedModel) != "" &&
			strings.TrimSpace(c.AI.EmbedBaseURL) == "" &&
			(c.AI.Provider != ProviderOpenAI || strings.TrimSpace(c.AI.BaseURL) == "") {
			errs = append(errs, errors.New("请配置 ai.embed_base_url，只有 OpenAI 兼容主模型可复用已填写的 ai.base_url"))
		}
		if revision := strings.TrimSpace(c.AI.EmbedRevision); revision != "" && !embedRevisionRE.MatchString(revision) {
			errs = append(errs, errors.New("ai.embed_revision 只能使用字母、数字、点、冒号、下划线和连字符，且最长 128 字符"))
		}
		if strings.TrimSpace(c.AI.STTModel) != "" &&
			strings.TrimSpace(c.AI.STTBaseURL) == "" &&
			(c.AI.Provider != ProviderOpenAI || strings.TrimSpace(c.AI.BaseURL) == "") {
			errs = append(errs, errors.New("请配置 ai.stt_base_url，只有 OpenAI 兼容主模型可复用已填写的 ai.base_url"))
		}
	default:
		errs = append(errs, fmt.Errorf("ai.engine 不支持: %q（中枢只支持 eino；CLI 自动干活请用 nbco-worker 交互式 PTY）", c.AI.Engine))
	}
	seenMCPNames := map[string]int{}
	for i := range c.MCPServers {
		m := &c.MCPServers[i]
		m.Name = strings.TrimSpace(m.Name)
		m.URL = strings.TrimSpace(m.URL)
		m.AccountLabel = strings.TrimSpace(m.AccountLabel)
		m.AccessDescription = strings.TrimSpace(m.AccessDescription)
		if m.UserID < 0 || m.UserID > 0 && (m.AccountLabel == "" || m.AccessDescription == "" || m.AllowInGroups || m.Tools == nil) {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: 个人连接需要正整数 user_id、账号标记、访问说明和工具白名单，且不允许群聊", i))
		}
		if utf8.RuneCountInString(m.AccountLabel) > 80 || utf8.RuneCountInString(m.AccessDescription) > 400 ||
			strings.IndexFunc(m.AccountLabel+m.AccessDescription, invalidBrandRune) >= 0 ||
			textfmt.RedactSecrets(m.AccountLabel) != m.AccountLabel || textfmt.RedactSecrets(m.AccessDescription) != m.AccessDescription ||
			strings.Contains(strings.ToLower(m.AccountLabel+m.AccessDescription), "credential:") {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: 账号标记和访问说明不能含凭据、控制字符，分别限 80、400 字", i))
		}
		if m.Name == "" || m.URL == "" {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: name 与 url 必填", i))
			continue
		}
		if !mcpServerNameRE.MatchString(m.Name) {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: name 只能使用字母、数字、下划线和连字符，且最长 64 字符", i))
		}
		if !permissionNameRE.MatchString(m.RequiredAction) {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: required_action 必须是小写权限标识", i))
		}
		for name, effect := range m.Tools {
			if name == "" || name != strings.TrimSpace(name) || strings.IndexFunc(name, invalidBrandRune) >= 0 ||
				(effect != "read" && effect != "write" && effect != "execute") {
				errs = append(errs, fmt.Errorf("mcp_servers[%d].tools 需使用上游原名及 read、write 或 execute", i))
			}
		}
		key := strings.ToLower(m.Name)
		if first, exists := seenMCPNames[key]; exists {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: name 与 mcp_servers[%d] 重复", i, first))
		} else {
			seenMCPNames[key] = i
		}
		parsed, err := url.Parse(m.URL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			errs = append(errs, fmt.Errorf("mcp_servers[%d]: url 必须是有效的 http/https 地址", i))
		}
	}
	return errors.Join(errs...)
}

func invalidBrandRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control)
}
