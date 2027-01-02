// Package httpapi 是 HTTP 入口：内嵌 Web 页 + REST 对话/任务接口 + 对外 MCP 端点 + CLI 回连端点。
// 认证支持 Authorization: Bearer <api token> 与 Telegram Mini App 签名；
// 两者都不使用查询参数，避免凭据进入访问日志。
package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/branding"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/config"
	"github.com/zdypro888/nbco/events"
	"github.com/zdypro888/nbco/knowledge"
	"github.com/zdypro888/nbco/maintenance"
	"github.com/zdypro888/nbco/mcpbridge"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

// Channel HTTP 渠道标识（Web 页与 REST 共用同一会话）。
const Channel = "api"

const (
	maxJSONBodyBytes       = 1 << 20
	maxIdempotencyKeyBytes = 200
	httpActionResultTTL    = 24 * time.Hour
	telegramWebhookPrefix  = "/api/telegram/"
)

var (
	errIdempotencyKeyRequired = errors.New("Idempotency-Key 必填")
	errIdempotencyKeyInvalid  = errors.New("Idempotency-Key 无效")
)

var Version = "dev"

func workerFinalization(id, claimID, kind string, payload any) store.WorkerRunFinalization {
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	hash := fmt.Sprintf("%x", sum[:])
	id = strings.TrimSpace(id)
	if id == "" {
		legacy := sha256.Sum256([]byte(strings.TrimSpace(claimID) + "\x00" + kind + "\x00" + hash))
		id = "legacy-" + fmt.Sprintf("%x", legacy[:16])
	}
	return store.WorkerRunFinalization{ID: id, Hash: hash}
}

//go:embed web/index.html
var indexHTML []byte

//go:embed web/mark.svg web/orb.svg web/horizon.svg web/flight.svg web/alpine.webp web/prism.svg web/shell.css web/shell.js
//go:embed web/data-view.js web/workspace.css web/workspace.js
//go:embed web/today.js web/waits.js web/evals.js web/extensions.js web/expenses.js web/expenses.css web/expense-forms.js web/expense-review.js
//go:embed web/app.css web/icons.svg web/app.js web/task-board.js web/login.js web/http-client.js web/team.js
//go:embed web/task-compose.js web/task-detail.js web/task-followups.js web/uploads.js web/inbox.js web/model-check.js web/assistant.js web/library.js web/schedules.js web/learning.js
var webAssets embed.FS

// LLMConfig worker 内置智能体的模型管道配置（/api/worker/llm 透传代理）。
// 中枢只做管道：model 服务端钉死、API key 不出中枢、内容不解析。
type LLMConfig struct {
	CodexFirst          bool // Display policy only. Identity and quota stay with the engine.
	Provider            string
	OpenAIAPI           string
	BaseURL             string // OpenAI 或 Claude/Anthropic 兼容网关地址；空 = 管道关闭
	APIKey              string
	Model               string
	MaxTokens           int
	MaxCompletionTokens int
	ReasoningEffort     string
	TimeoutMS           int
}

// Server HTTP 入口。
type Server struct {
	store                  *store.Store
	orch                   *chat.Orchestrator
	deps                   tools.Deps
	bus                    *events.Bus // 系统事件总线（可为 nil）：worker 绑定/任务提交等交 AI 分析
	llm                    LLMConfig
	testingModel           atomic.Bool
	lastModelTest          atomic.Pointer[modelObservation]
	llmMu                  sync.Mutex
	llmSem                 chan struct{} // llm 管道限并发（与 sched/events 同理：护住模型网关）
	fileStorePath          string
	downloadPath           string
	telegramToken          string
	telegramBootstrap      bool
	stopInboxWatch         <-chan struct{}
	telegramWebhookPath    string
	telegramWebhookHandler http.Handler
	ihtmlHandler           http.Handler
	ihtmlTickets           *ihtmlTicketManager
	ihtmlClose             func() error
	maintenance            *maintenance.Runner
}

// New 创建 HTTP 入口。
func New(s *store.Store, orch *chat.Orchestrator, deps tools.Deps, bus *events.Bus, llm LLMConfig, fileStorePath, downloadPath, telegramToken string, lifecycle *maintenance.Runner) *Server {
	return &Server{store: s, orch: orch, deps: deps, bus: bus, llm: llm,
		llmSem: make(chan struct{}, llmProxyConcurrency), fileStorePath: fileStorePath,
		downloadPath: downloadPath, telegramToken: strings.TrimSpace(telegramToken), maintenance: lifecycle}
}

func (s *Server) brandName() string {
	if s == nil {
		return branding.DefaultName
	}
	return branding.Name(s.deps.BrandName)
}

// SetTelegramWebhook mounts the transport-owned receiver on the same HTTP
// server as the rest of the instance. The handler performs its own Telegram
// secret verification before committing an update to the durable inbox.
func (s *Server) SetTelegramWebhook(webhookPath string, handler http.Handler) error {
	webhookPath = strings.TrimSpace(webhookPath)
	parsed, err := url.ParseRequestURI(webhookPath)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path == "" || parsed.Path == "/" || handler == nil {
		return errors.New("telegram webhook path/handler 无效")
	}
	if parsed.Path != path.Clean(parsed.Path) || strings.HasSuffix(parsed.Path, "/") ||
		!strings.HasPrefix(parsed.Path, telegramWebhookPrefix) || parsed.Path == telegramWebhookPrefix {
		return fmt.Errorf("telegram webhook path 必须是 %s 下的规范叶子路径", telegramWebhookPrefix)
	}
	s.telegramWebhookPath = parsed.Path
	s.telegramWebhookHandler = handler
	return nil
}

// Handler 组装路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	assets := controlCenter()
	index := bytes.ReplaceAll(indexHTML, []byte("{{ASSET_PREFIX}}"), []byte(assets.prefix))
	if s.telegramWebhookHandler != nil {
		mux.Handle("POST "+s.telegramWebhookPath, s.telegramWebhookHandler)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		nonce, err := newCSPNonce()
		if err != nil {
			http.Error(w, "control center unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy(nonce))
		page := bytes.ReplaceAll(index, []byte("{{CSP_NONCE}}"), []byte(nonce))
		page = bytes.ReplaceAll(page, []byte("{{BRAND_NAME}}"), []byte(html.EscapeString(s.brandName())))
		_, _ = w.Write(page)
	})
	mux.Handle("GET /assets/", assets)
	if s.ihtmlHandler != nil {
		workspaceRedirect := http.RedirectHandler("/?view=workspace", http.StatusTemporaryRedirect)
		mux.Handle("GET /ui", workspaceRedirect)
		mux.Handle("GET /ui/{$}", workspaceRedirect)
		mux.Handle("/ui/", http.StripPrefix("/ui", s.ihtmlHandler))
		mux.HandleFunc("POST /api/ihtml/ticket", s.handleIHTMLTicket)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		// 探活 DB：死 200 会让流量继续打到一个 DB 已断的实例。短超时避免 healthz 自身拖垮。
		if s.store == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := s.store.Ping(ctx); err != nil {
			slog.Warn("healthz DB 探活失败", "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("db unavailable"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /version", s.handleVersion)
	mux.HandleFunc("GET /downloads/worker/{name}", s.handleWorkerDownloadBinary)
	mux.HandleFunc("GET /api/bootstrap", s.handleBootstrapStatus)
	mux.HandleFunc("POST /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("POST /api/join", s.handleJoin)
	mux.HandleFunc("POST /api/chat", s.handleChat)
	mux.HandleFunc("GET /api/assistant/history", s.handleAssistantHistory)
	mux.HandleFunc("POST /api/assistant/new-topic", s.handleNewTopic)
	mux.HandleFunc("GET /api/me", s.handleMe)
	mux.HandleFunc("GET /api/me/connections", s.handleConnections)
	mux.HandleFunc("POST /api/me/connections", s.handleConnectionDecision)
	mux.HandleFunc("GET /api/me/programs", s.handlePrograms)
	mux.HandleFunc("POST /api/me/programs", s.handleSubmitProgram)
	mux.HandleFunc("GET /api/me/programs/{id}", s.handleProgramReview)
	mux.HandleFunc("POST /api/me/programs/{id}", s.handleProgramDecision)
	mux.HandleFunc("GET /api/inbox", s.handleInbox)
	mux.HandleFunc("POST /api/inbox/read", s.handleReadInbox)
	mux.HandleFunc("GET /api/inbox/{id}/file", s.handleInboxFile)
	mux.HandleFunc("GET /api/users", s.handleUsers)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/data/sources", s.handleDataSources)
	mux.HandleFunc("GET /api/data/{source}", s.handleReadData)
	mux.HandleFunc("GET /api/task-board", s.handleTaskBoard)
	mux.HandleFunc("GET /api/task-followups", s.handleTaskFollowups)
	mux.HandleFunc("POST /api/task-followups/{id}", s.handleTaskFollowupReview)
	mux.HandleFunc("POST /api/task-followups/batch", s.handleTaskFollowupReview)
	mux.HandleFunc("GET /api/task-options", s.handleTaskOptions)
	mux.HandleFunc("GET /api/tasks/{id}/activity", s.handleTaskActivity)
	mux.HandleFunc("POST /api/tasks/{id}/dispatch", s.handleTaskDispatch)
	mux.HandleFunc("GET /api/me/tasks", s.handleMyTasks)
	mux.HandleFunc("GET /api/me/review", s.handleReview)
	mux.HandleFunc("GET /api/me/assigned", s.handleAssigned)
	mux.HandleFunc("GET /api/schedules", s.handleSchedules)
	mux.HandleFunc("POST /api/tools/{name}", s.handleToolInvoke)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/admin/workers", s.handleAdminWorkers)
	mux.HandleFunc("POST /api/admin/workers/{id}/binding-code", s.handleWorkerBindingCode)
	mux.HandleFunc("GET /api/admin/task-queue", s.handleAdminTaskQueue)
	mux.HandleFunc("GET /api/admin/worker-runs", s.handleAdminWorkerRuns)
	mux.HandleFunc("GET /api/admin/learning", s.handleAdminLearning)
	mux.HandleFunc("GET /api/admin/practices", s.handleWorkerPractices)
	mux.HandleFunc("GET /api/admin/practices/{id}", s.handleWorkerPractices)
	mux.HandleFunc("POST /api/admin/practices/{id}", s.handleWorkerPractices)
	mux.HandleFunc("POST /api/admin/practices/{id}/preview", s.handlePracticePreview)
	mux.HandleFunc("POST /api/admin/practices/{id}/suggest", s.handlePracticeSuggestion)
	mux.HandleFunc("GET /api/admin/evals", s.handleAdminEvals)
	mux.HandleFunc("POST /api/admin/evals/{id}/review", s.handleReviewEvalCase)
	mux.HandleFunc("POST /api/admin/evals/run", s.handleAdminRunEvals)
	mux.HandleFunc("GET /api/admin/decisions", s.handleAdminDecisions)
	mux.HandleFunc("GET /api/admin/approvals", s.handleAdminApprovals)
	mux.HandleFunc("GET /api/admin/action-turns", s.handleAdminActionTurns)
	mux.HandleFunc("GET /api/admin/ops", s.handleAdminOps)
	mux.HandleFunc("GET /api/admin/maintenance", s.handleAdminMaintenance)
	mux.HandleFunc("POST /api/admin/maintenance/run", s.handleAdminRunMaintenance)
	mux.HandleFunc("GET /api/admin/capabilities", s.handleAdminCapabilities)
	mux.HandleFunc("GET /api/admin/workflows", s.handleAdminWorkflows)
	mux.HandleFunc("POST /api/admin/workflows/start", s.handleAdminStartWorkflow)
	mux.HandleFunc("GET /api/admin/ai-settings", s.handleAdminAISettings)
	mux.HandleFunc("POST /api/admin/ai-settings", s.handleAdminSetAISettings)
	mux.HandleFunc("POST /api/admin/ai-settings/test", s.handleTestAIModel)
	mux.HandleFunc("GET /api/files", s.handleListFiles)
	mux.HandleFunc("GET /api/today", s.handleToday)
	mux.HandleFunc("GET /api/admin/task-waits", s.handleTaskWaits)
	mux.HandleFunc("GET /api/expenses", s.handleExpenses)
	mux.HandleFunc("DELETE /api/expenses/aliases/{id}", s.handleForgetExpenseAlias)
	mux.HandleFunc("POST /api/expenses/policies/{id}", s.handleExpensePolicy)
	mux.HandleFunc("GET /api/expenses/{id}/proofs/{file}", s.handleExpenseProof)
	mux.HandleFunc("GET /api/expenses/{id}/history", s.handleExpenseHistory)
	mux.HandleFunc("POST /api/expenses/reconcile", s.handleReconcile)
	mux.HandleFunc("POST /api/files", s.handleUploadFile)
	mux.HandleFunc("GET /api/files/{id}", s.handleDownloadFile)
	mux.HandleFunc("POST /api/tasks/{id}/attachments", s.handleAttachFile)
	// AI 员工（worker client）接口。任务队列走 HTTP（DB 为准），WS 做实时增强。
	mux.HandleFunc("POST /api/worker/bind", s.handleWorkerBind)
	mux.HandleFunc("POST /api/worker/capabilities", s.handleWorkerCapabilities)
	mux.HandleFunc("POST /api/worker/llm", s.handleWorkerLLM)
	mux.HandleFunc("POST "+workerproto.ManagedResponsesPath, s.handleWorkerLLM)
	mux.HandleFunc("GET /api/worker/runtime", s.handleWorkerRuntime)
	mux.HandleFunc("POST /api/worker/openai/v1/responses", s.handleWorkerOpenAIResponses)
	mux.HandleFunc("POST /api/worker/openai/v1/responses/compact", s.handleWorkerOpenAIResponsesCompact)
	mux.HandleFunc("GET /api/worker/next", s.handleWorkerNext)
	mux.HandleFunc("POST /api/worker/research", s.handleWorkerResearch)
	mux.HandleFunc("POST /api/worker/heartbeat", s.handleWorkerHeartbeat)
	mux.HandleFunc("POST /api/worker/progress", s.handleWorkerProgress)
	mux.HandleFunc("POST /api/worker/session", s.handleWorkerSession)
	mux.HandleFunc("POST /api/worker/request-input", s.handleWorkerRequestInput)
	mux.HandleFunc("POST /api/worker/fail", s.handleWorkerFail)
	mux.HandleFunc("POST /api/worker/submit", s.handleWorkerSubmit)
	mux.HandleFunc("GET /api/worker/files/{id}", s.handleWorkerDownloadFile)
	mux.HandleFunc("POST /api/worker/artifacts", s.handleWorkerArtifact)
	mux.HandleFunc("GET /api/worker/ws", s.handleWorkerWS)
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(s.mcpServer, nil))
	return securityHeaders(mux)
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "db unavailable", http.StatusServiceUnavailable)
		return
	}
	if strings.TrimSpace(s.telegramToken) != "" {
		ready, ok := s.deps.Notifier.(interface{ Ready() bool })
		if !ok || !ready.Ready() {
			http.Error(w, "telegram unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ready"))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy(""))
		next.ServeHTTP(w, r)
	})
}

func newCSPNonce() (string, error) {
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(raw[:]), nil
}

func contentSecurityPolicy(scriptNonce string) string {
	scriptSrc := "'self' https://telegram.org"
	if scriptNonce = strings.TrimSpace(scriptNonce); scriptNonce != "" {
		scriptSrc += " 'nonce-" + scriptNonce + "'"
	}
	return "default-src 'self'; script-src " + scriptSrc + "; style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; font-src 'self' https://cdn.jsdelivr.net data:; img-src 'self' data: blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'self' https://web.telegram.org https://*.telegram.org"
}

func mustWebAssetFS() fs.FS {
	sub, err := fs.Sub(webAssets, "web")
	if err != nil {
		panic(err)
	}
	return sub
}

// authenticate 解析 Bearer token 并返回启用状态的用户。
func (s *Server) authenticate(r *http.Request) *store.User {
	if strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" {
		u, err := s.ihtmlUserFromTicket(r, false)
		if err != nil {
			return nil
		}
		return u
	}
	if raw := strings.TrimSpace(r.Header.Get("X-Telegram-Init-Data")); raw != "" {
		tgID, ok := validateTelegramInitData(raw, s.telegramToken, time.Now(), telegramInitDataMaxAge)
		if !ok {
			return nil
		}
		u, err := s.store.UserByIdentity(r.Context(), "telegram", strconv.FormatInt(tgID, 10))
		if err != nil || u.Status != store.UserActive {
			return nil
		}
		return u
	}
	auth := r.Header.Get("Authorization")
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == "" || token == auth {
		return nil
	}
	u, err := s.store.UserByAPIToken(r.Context(), token)
	if err != nil || u.Status != store.UserActive {
		return nil
	}
	return u
}

// requireUser 认证失败时写 401 并返回 nil。
func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) *store.User {
	// Private lists and denied reads can both go stale when the user,
	// permissions or queue changes. Keep explicit endpoint directives.
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	u := s.authenticate(r)
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未认证"})
	}
	return u
}

func writeJSON(w http.ResponseWriter, code int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	return json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeJSONLimit(w, r, dst, maxJSONBodyBytes)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("请求正文只能包含一个 JSON 值")
		}
		return err
	}
	return nil
}

func requestIdempotencyKey(r *http.Request, required bool) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		if required {
			return "", errIdempotencyKeyRequired
		}
		return "", nil
	}
	if len(key) > maxIdempotencyKeyBytes {
		return "", errIdempotencyKeyInvalid
	}
	return key, nil
}

func httpActionKey(userID int64, kind, requestKey string) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(userID, 10) + "\x00" +
		strings.TrimSpace(kind) + "\x00" + strings.TrimSpace(requestKey)))
	return fmt.Sprintf("http:%x", sum[:])
}

func payloadHash(payload []byte) string {
	if json.Valid(payload) {
		dec := json.NewDecoder(bytes.NewReader(payload))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err == nil {
			if canonical, err := json.Marshal(value); err == nil {
				payload = canonical
			}
		}
	}
	sum := sha256.Sum256(payload)
	return fmt.Sprintf("%x", sum[:])
}

func (s *Server) beginHTTPAction(ctx context.Context, userID int64, kind string, payload []byte, requestKey string) (*store.ExternalActionReceipt, bool, error) {
	if s.store == nil {
		return nil, false, errors.New("存储尚未就绪")
	}
	return s.store.BeginExternalAction(ctx, httpActionKey(userID, kind, requestKey), kind, payloadHash(payload))
}

func writeHTTPActionClaimError(w http.ResponseWriter, err error, receipt *store.ExternalActionReceipt) {
	switch {
	case errors.Is(err, errIdempotencyKeyRequired):
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "写入操作必须提供 Idempotency-Key"})
	case errors.Is(err, errIdempotencyKeyInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Idempotency-Key 过长或无效"})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Idempotency-Key 已用于另一项操作"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法登记操作"})
	case receipt != nil && receipt.Status == store.ExternalActionCompleted && receipt.ResultUntil != nil &&
		time.Now().UTC().Before(*receipt.ResultUntil):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, receipt.ResultText)
	case receipt != nil:
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":  "该请求已被处理；为避免重复执行不会自动重放，请刷新数据核对结果",
			"status": receipt.Status,
		})
	default:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该请求已被处理"})
	}
}

func (s *Server) failHTTPAction(parent context.Context, key string, cause error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	if err := s.store.FailExternalAction(ctx, key, textfmt.RedactSecrets(cause.Error())); err != nil {
		slog.Warn("HTTP 操作失败状态保存失败", "action", key, "err", err)
	}
}

func (s *Server) completeHTTPActionWithResult(parent context.Context, key string, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	if len(raw) > maxJSONBodyBytes {
		return s.store.CompleteExternalAction(ctx, key)
	}
	return s.store.CompleteExternalActionWithResult(ctx, key, string(raw), time.Now().UTC().Add(httpActionResultTTL))
}

func (s *Server) completeRecoverableHTTPActionWithResult(parent context.Context, key string, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	if len(raw) > maxJSONBodyBytes {
		return s.store.CompleteRecoverableExternalAction(ctx, key)
	}
	return s.store.CompleteRecoverableExternalActionWithResult(ctx, key, string(raw), time.Now().UTC().Add(httpActionResultTTL))
}

// truncateRunes 转发到 textfmt.TruncateRunes（跨包共享实现）。
func truncateRunes(s string, n int) string { return textfmt.TruncateRunes(s, n) }

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := decodeJSON(w, r, &req); err != nil || strings.TrimSpace(req.Message) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message 必填"})
		return
	}
	key, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	turnCtx := chat.WithTurnSourceKey(r.Context(), httpActionKey(u.ID, "chat", key))
	reply, err := s.orch.HandleMessageResult(turnCtx, u, Channel, req.Message)
	if err != nil {
		if errors.Is(err, store.ErrTurnInProgress) || errors.Is(err, store.ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "幂等键正在处理或已用于其他输入"})
			return
		}
		slog.Error("API 对话失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "对话处理失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reply": reply.Text, "actions": reply.Actions})
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if err := s.orch.MarkTurnDelivered(ackCtx, reply.TurnID); err != nil {
		slog.Warn("API 对话交付状态落库失败", "turn", reply.TurnID, "err", err)
	}
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	data := map[string]any{
		"id": u.ID, "name": u.Name, "is_superadmin": u.IsSuperadmin,
		"is_worker": u.IsWorker, "owner_id": u.OwnerID,
	}
	if !u.IsWorker && strings.TrimSpace(r.Header.Get("X-Ihtml-User")) == "" {
		data["can_review_programs"] = tools.CanReviewPrograms(r.Context(), s.deps, u)
		if views, err := tools.ConnectionViews(r.Context(), s.deps, u); err == nil && len(views) > 0 {
			data["has_connections"] = true
		}
	}
	if unread, err := s.store.InboxUnread(r.Context(), u.ID); err == nil {
		data["unread_notifications"] = unread
	}
	if u.IsSuperadmin {
		model := s.runtimeLLMModel(r.Context())
		data["current_model"] = model
		data["model_observation"] = s.modelObservation(model)
	}
	writeJSON(w, http.StatusOK, data)
}

// A client navigating away cancels outstanding reads. Do not suppress a
// database failure or timeout merely because the request also ended.
func canceledRead(r *http.Request, err error) bool {
	return errors.Is(r.Context().Err(), context.Canceled) && errors.Is(err, context.Canceled)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	days := 0
	if raw := r.URL.Query().Get("work_days"); raw != "" {
		var err error
		days, err = strconv.Atoi(raw)
		if err != nil || days < 1 || days > 90 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "work_days 必须是 1 到 90 的整数"})
			return
		}
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit 必须是 1 到 100 的整数"})
			return
		}
		limit = parsed
	}
	offset := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed > 10_000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "offset 必须是 0 到 10000 的整数"})
			return
		}
		offset = parsed
	}
	filters := map[string]string{}
	if status := strings.TrimSpace(r.URL.Query().Get("status")); status != "" {
		if status != store.UserActive && status != store.UserDisabled {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status 必须是 active 或 disabled"})
			return
		}
		filters["status"] = status
	}
	switch kind := strings.TrimSpace(r.URL.Query().Get("kind")); kind {
	case "":
	case "human":
		filters["is_worker"] = "false"
	case "worker":
		filters["is_worker"] = "true"
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kind 必须是 human 或 worker"})
		return
	}
	var terms []string
	if query := strings.TrimSpace(r.URL.Query().Get("q")); query != "" {
		terms = []string{query}
	}
	rows, err := s.store.ReadData(r.Context(), u.ID, u.IsSuperadmin, store.DataReadQuery{
		Source: "users", Terms: terms, Filters: filters, Limit: limit, Offset: offset,
	})
	if err != nil {
		if canceledRead(r, err) {
			return
		}
		slog.Error("读取成员目录失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取成员目录失败"})
		return
	}
	page := map[string]any{
		"users": rows, "limit": limit, "offset": offset, "next_offset": offset + len(rows),
	}
	if days > 0 && !u.IsWorker && strings.TrimSpace(r.Header.Get("X-Ihtml-User")) == "" {
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			var item struct {
				ID int64 `json:"user_id"`
			}
			if err := json.Unmarshal(row, &item); err != nil || item.ID <= 0 {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法读取成员编号"})
				return
			}
			if u.IsSuperadmin || item.ID == u.ID {
				ids = append(ids, item.ID)
			}
		}
		work, err := s.store.WorkResults(r.Context(), u.ID, ids, days)
		if err != nil {
			if canceledRead(r, err) {
				return
			}
			slog.Error("读取成员工作统计失败", "user", u.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取成员工作统计失败"})
			return
		}
		page["work_results"] = work
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "q 不能为空"})
		return
	}
	if runes := []rune(query); len(runes) > 200 {
		query = string(runes[:200])
	}
	resources, err := s.store.WorkspaceCandidates(r.Context(), u.ID, u.IsSuperadmin, store.WorkspaceCandidateFilter{
		Terms: []string{query}, Limit: 30,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索工作对象失败"})
		return
	}
	users, err := s.store.ReadData(r.Context(), u.ID, u.IsSuperadmin, store.DataReadQuery{
		Source: "users", Terms: []string{query}, Limit: 30,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "搜索成员失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": query, "resources": resources, "users": users})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version": Version,
		"go":      runtime.Version(),
	})
}

func (s *Server) requireSuper(w http.ResponseWriter, r *http.Request) *store.User {
	u := s.requireUser(w, r)
	if u == nil {
		return nil
	}
	if !u.IsSuperadmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "需要超级管理员权限"})
		return nil
	}
	return u
}

func (s *Server) handleAdminWorkers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	ownerID := u.ID
	if u.IsSuperadmin {
		ownerID = 0
	}
	ws, err := s.store.ListWorkers(r.Context(), ownerID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取 worker 失败"})
		return
	}
	ids := make([]int64, 0, len(ws))
	for _, worker := range ws {
		ids = append(ids, worker.ID)
	}
	caps, err := s.store.WorkerCapabilities(r.Context(), ids)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取 worker 能力失败"})
		return
	}
	var activity map[int64]store.WorkerActivity
	if u.IsSuperadmin && r.URL.Query().Get("activity") == "1" {
		activity, err = s.store.WorkerActivities(r.Context(), ids)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取工作机队列和模型记录失败"})
			return
		}
	}
	var bindings map[int64]store.WorkerBindingState
	if r.URL.Query().Get("downloads") == "1" && len(ws) > 0 && !u.IsWorker && r.Header.Get("X-Ihtml-User") == "" {
		bindings, err = s.store.WorkerBindingStates(r.Context(), u.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取工作机绑定状态失败"})
			return
		}
	}
	model := s.runtimeLLMModel(r.Context())
	builtin := s.workerRoute("builtin", model)
	now := time.Now()
	out := make([]map[string]any, 0, len(ws))
	for _, worker := range ws {
		item := map[string]any{
			"id": worker.ID, "name": worker.Name, "status": worker.Status,
			"owner_id": worker.OwnerID, "admin": worker.IsSuperadmin,
			"online": dOnline(s, worker.ID), "last_seen": worker.WorkerLastSeen,
			"recently_active": worker.WorkerRecentlyActive(now),
			"capability":      caps[worker.ID],
		}
		if cap := caps[worker.ID]; worker.Status == store.UserActive && builtin.RequiresResponses && cap != nil &&
			!slices.Contains(cap.Capabilities, workerproto.ResponsesCapability) {
			item["requires_upgrade"] = true
		}
		if a, ok := activity[worker.ID]; ok {
			item["activity"] = a
		}
		if b, ok := bindings[worker.ID]; ok {
			item["bound"] = b.Bound
			if b.ExpiresAt != nil {
				item["binding_expires_at"] = b.ExpiresAt
			}
		}
		out = append(out, item)
	}
	result := map[string]any{"workers": out}
	if r.URL.Query().Get("downloads") == "1" {
		result["downloads"] = s.workerDownloads()
	}
	if u.IsSuperadmin {
		result["model_routes"] = map[string]workerModelRoute{
			"builtin": builtin,
			"codex":   s.workerRoute("codex", model),
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func dOnline(s *Server, workerID int64) bool {
	return s.deps.Workers != nil && s.deps.Workers.Online(workerID)
}

func (s *Server) handleAdminTaskQueue(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	ts, err := s.store.TaskQueue(r.Context(), strings.TrimSpace(r.URL.Query().Get("scope")), 200)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务队列失败"})
		return
	}
	tasks, err := s.tasksJSON(r.Context(), ts, u)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务参与者失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleAdminWorkerRuns(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	const limit = 200
	params, ok := listQuery(w, r, "scope")
	if !ok {
		return
	}
	scope := strings.TrimSpace(params.Get("scope"))
	if scope == "" {
		scope = "queue"
	}
	runs, err := s.store.ListWorkerRuns(r.Context(), u.ID, true, scope, limit+1)
	if errors.Is(err, store.ErrInvalidDataQuery) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的执行记录范围"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取 Worker 执行队列失败"})
		return
	}
	more := len(runs) > limit
	if more {
		runs = runs[:limit]
	}
	out := make([]workerRunJSON, 0, len(runs))
	ids := make([]int64, 0, 2*len(runs))
	for _, run := range runs {
		ids = append(ids, run.WorkerID, run.RequestedBy)
	}
	names, err := s.store.UserNamesByID(r.Context(), ids)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取执行参与者失败"})
		return
	}
	for _, run := range runs {
		item := toWorkerRunJSON(run)
		item.WorkerName = names[run.WorkerID]
		item.RequestedByName = names[run.RequestedBy]
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out, "has_more": more, "scope": scope, "visibility": "company"})
}

func (s *Server) handleAdminLearning(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" {
		status = store.LearningStatusPending
	}
	items, err := s.store.ListLearningCandidates(r.Context(), status, strings.TrimSpace(r.URL.Query().Get("kind")), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取学习候选失败"})
		return
	}
	usage, err := s.store.AssetUsageStatsSince(r.Context(), time.Now().Add(-30*24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取学习使用成效失败"})
		return
	}
	effectiveness, err := s.store.ListAssetEffectivenessSince(r.Context(), time.Now().Add(-30*24*time.Hour), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取学习资产归因失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"candidates": items, "asset_usage_30d": usage, "asset_effectiveness_30d": effectiveness,
	})
}

func (s *Server) handleAdminEvals(w http.ResponseWriter, r *http.Request) {
	u := s.evalAdmin(w, r)
	if u == nil {
		return
	}
	cases, err := s.store.ListConversationEvalCases(r.Context(), false, 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取评测案例失败"})
		return
	}
	runs, err := s.store.ListConversationEvalRuns(r.Context(), 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取评测记录失败"})
		return
	}
	stats, err := s.store.ConversationEvalStats(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取评测状态失败"})
		return
	}
	seeds, err := s.store.EvalSeeds(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "读取失败案例摘要失败"})
		return
	}
	for i := range seeds {
		seeds[i].Tools = slices.DeleteFunc(seeds[i].Tools, func(name string) bool { return !tools.IsBuiltinTool(name) })
	}
	writeJSON(w, http.StatusOK, map[string]any{"cases": cases, "runs": runs, "stats": stats, "seeds": seeds})
}

func (s *Server) handleAdminRunEvals(w http.ResponseWriter, r *http.Request) {
	u := s.evalAdmin(w, r)
	if u == nil {
		return
	}
	if s.orch == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "AI 编排器不可用"})
		return
	}
	var req evalRunRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体必须是 JSON 对象"})
		return
	}
	if err := s.validateEvalRequest(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var cases []*store.ConversationEvalCase
	if req.CaseID > 0 {
		evalCase, err := s.store.ConversationEvalCaseByID(r.Context(), req.CaseID)
		if err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, store.ErrNotFound) {
				code = http.StatusNotFound
			}
			writeJSON(w, code, map[string]string{"error": "评测案例不存在"})
			return
		}
		if !evalCase.Enabled {
			writeJSON(w, 409, map[string]string{"error": "请先核对脱敏内容并启用案例"})
			return
		}
		cases = []*store.ConversationEvalCase{evalCase}
	} else {
		var err error
		cases, err = s.store.ListConversationEvalCases(r.Context(), true, 20)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取启用评测案例失败"})
			return
		}
	}
	requestKey, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	payload, _ := json.Marshal(req)
	receipt, created, err := s.beginHTTPAction(r.Context(), u.ID, "eval:run", payload, requestKey)
	if err != nil || !created {
		writeHTTPActionClaimError(w, err, receipt)
		return
	}
	runs := make([]*store.ConversationEvalRun, 0, len(cases))
	for _, evalCase := range cases {
		run, err := s.orch.RunEvalCase(r.Context(), u, evalCase)
		if err != nil {
			s.failHTTPAction(r.Context(), receipt.Key, err)
			slog.Error("执行模型评测失败", "case", evalCase.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存评测结果失败"})
			return
		}
		runs = append(runs, run)
		if req.Compare {
			model := req.Model
			if model == "" {
				var baseline struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(run.Details, &baseline) == nil {
					model = baseline.Model
				}
			}
			candidate, err := s.orch.RunEvalVariant(r.Context(), u, evalCase, chat.EvalVariant{Baseline: run.ID, Model: model, Guidance: req.Guidance})
			if err != nil {
				s.failHTTPAction(r.Context(), receipt.Key, err)
				writeJSON(w, 500, map[string]string{"error": "基准结果已保存，对照未完成，请查看评测记录"})
				return
			}
			runs = append(runs, candidate)
		}
	}
	response := map[string]any{"runs": runs}
	if err := s.completeHTTPActionWithResult(r.Context(), receipt.Key, response); err != nil {
		slog.Error("评测完成状态保存失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "评测已执行，但结果状态无法确认；请刷新数据核对"})
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleAdminDecisions(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	if _, err := s.store.BuildDecisionQueue(r.Context(), u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "刷新决策队列失败"})
		return
	}
	const limit = 50
	items, err := s.store.ListDecisionItems(r.Context(), u.ID, "open", limit+1)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取决策队列失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"decisions": items[:min(len(items), limit)], "has_more": len(items) > limit, "visibility": "personal"})
}

func (s *Server) handleAdminApprovals(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	const limit = 50
	items, err := s.store.ListPendingApprovals(r.Context(), limit+1)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取待确认操作失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": items[:min(len(items), limit)], "has_more": len(items) > limit, "visibility": "company"})
}

func (s *Server) handleAdminActionTurns(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	params, ok := listQuery(w, r, "scope")
	if !ok {
		return
	}
	scope := strings.TrimSpace(params.Get("scope"))
	if scope == "" {
		scope = "self"
	}
	if scope != "self" && scope != "all" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scope 仅支持 self 或 all"})
		return
	}
	userID := u.ID
	if scope == "all" {
		if !u.IsSuperadmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权查看全公司动作日志"})
			return
		}
		userID = 0
	}
	items, err := s.store.ListActionTurns(r.Context(), userID, 81)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取动作日志失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"turns": items[:min(len(items), 80)], "scope": scope, "has_more": len(items) > 80})
}

func (s *Server) handleAdminOps(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	migrations, err := s.store.AppliedMigrations(r.Context(), 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取迁移状态失败"})
		return
	}
	einoRuntime, err := s.store.EinoRuntimeStats(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取 Eino 运行状态失败"})
		return
	}
	fileIndex, err := s.store.FileContentIndexStats(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取文件索引状态失败"})
		return
	}
	fileIndexStatus := structToMap(fileIndex)
	fileIndexStatus["vector_configured"] = s.deps.Semantic != nil && s.deps.Semantic.Enabled()
	messageIndex := map[string]any{"configured": false}
	if s.deps.Knowledge != nil && s.deps.Semantic != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		stats, statsErr := s.deps.Knowledge.MessageIndexStats(ctx)
		cancel()
		if statsErr != nil {
			messageIndex = map[string]any{"configured": true, "error": statsErr.Error()}
		} else {
			messageIndex = structToMap(stats)
			messageIndex["configured"] = true
		}
	}
	semanticStatus := map[string]any{"configured": false}
	if s.deps.Semantic != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		semanticStatus = structToMap(s.deps.Semantic.Health(ctx))
		cancel()
	}
	now := time.Now()
	workEvidence, err := s.store.WorkEvidenceStatsSince(r.Context(), now.Add(-7*24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取工作证据状态失败"})
		return
	}
	recentEvidence, err := s.store.RecentWorkEvidence(r.Context(), now.Add(-7*24*time.Hour), 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取近期工作证据失败"})
		return
	}
	materialStats, err := s.store.MaterialCaseStats(r.Context(), 0)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取材料处理状态失败"})
		return
	}
	materials, err := s.store.MaterialCases(r.Context(), 0, false, 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取待处理材料失败"})
		return
	}
	assetUsage, err := s.store.AssetUsageStatsSince(r.Context(), now.Add(-30*24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取学习资产成效失败"})
		return
	}
	evalStats, err := s.store.ConversationEvalStats(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取模型评测状态失败"})
		return
	}
	productHealth, err := s.store.ProductHealthStats(r.Context(), now.Add(-24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取产品健康状态失败"})
		return
	}
	var maintenanceStatus any = maintenance.Status{}
	if s.maintenance != nil {
		status, statusErr := s.maintenance.Status(r.Context())
		if statusErr != nil {
			maintenanceStatus = map[string]any{"enabled": true, "error": statusErr.Error()}
		} else {
			maintenanceStatus = status
		}
	}
	model := s.runtimeLLMModel(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    Version,
		"go":         runtime.Version(),
		"migrations": migrations,
		"workers": map[string]any{
			"hub_configured": s.deps.Workers != nil,
		},
		"engine":            s.engineHealth(),
		"current_model":     model,
		"model_observation": s.modelObservation(model),
		"eino_runtime":      einoRuntime,
		"semantic_index":    semanticStatus,
		"file_index":        fileIndexStatus,
		"message_index":     messageIndex,
		"work_evidence":     workEvidence,
		"recent_evidence":   recentEvidence,
		"materials":         map[string]any{"stats": materialStats, "active": materials},
		"learning":          map[string]any{"asset_usage_30d": assetUsage},
		"evals":             evalStats,
		"product_health":    productHealth,
		"maintenance":       maintenanceStatus,
	})
}

func (s *Server) handleAdminMaintenance(w http.ResponseWriter, r *http.Request) {
	if s.requireSuper(w, r) == nil {
		return
	}
	if s.maintenance == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "数据生命周期维护未配置"})
		return
	}
	status, err := s.maintenance.Status(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取数据维护状态失败"})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleAdminRunMaintenance(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	if s.maintenance == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "数据生命周期维护未配置"})
		return
	}
	var req struct {
		Mode string   `json:"mode"`
		Jobs []string `json:"jobs"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.Mode == "" {
		req.Mode = "inspect"
	}
	if req.Mode != "inspect" && req.Mode != "apply" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode 只支持 inspect 或 apply"})
		return
	}
	dryRun := req.Mode == "inspect"
	payload, _ := json.Marshal(req)
	actionKey := ""
	if !dryRun {
		requestKey, keyErr := requestIdempotencyKey(r, true)
		if keyErr != nil {
			writeHTTPActionClaimError(w, keyErr, nil)
			return
		}
		receipt, created, claimErr := s.beginHTTPAction(r.Context(), u.ID, "maintenance:apply", payload, requestKey)
		if claimErr != nil || !created {
			writeHTTPActionClaimError(w, claimErr, receipt)
			return
		}
		actionKey = receipt.Key
	}
	runs, err := s.maintenance.RunNow(r.Context(), req.Jobs, dryRun)
	if err != nil {
		if actionKey != "" {
			s.failHTTPAction(r.Context(), actionKey, err)
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "数据维护未完整执行", "detail": err.Error(), "runs": runs})
		return
	}
	response := map[string]any{"mode": req.Mode, "runs": runs}
	if actionKey != "" {
		if err := s.completeHTTPActionWithResult(r.Context(), actionKey, response); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "维护已执行，但结果状态无法确认；请刷新运维状态核对"})
			return
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func structToMap(value any) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return map[string]any{"configured": true, "error": err.Error()}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{"configured": true, "error": err.Error()}
	}
	if out == nil {
		return make(map[string]any)
	}
	return out
}

func (s *Server) handleAdminCapabilities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	deps := s.deps
	if deps.Store == nil {
		deps.Store = s.store
	}
	caps, err := tools.CapabilityRegistry(r.Context(), deps, u, u.IsSuperadmin)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取能力目录失败"})
		return
	}
	for i := range caps {
		caps[i].Title = ihtmlToolTitles[caps[i].Name]
	}
	writeJSON(w, http.StatusOK, map[string]any{"capabilities": caps})
}

func (s *Server) handleToolInvoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "工具不存在或无权限"})
		return
	}
	var args json.RawMessage
	var object map[string]json.RawMessage
	if err := decodeJSON(w, r, &args); err != nil || json.Unmarshal(args, &object) != nil || object == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "工具参数必须是 JSON 对象"})
		return
	}
	var followupID int64
	if raw, ok := object["followup_id"]; ok && name == "assign_task" {
		if !allowFollowup(w, r, u) {
			return
		}
		if json.Unmarshal(raw, &followupID) != nil || followupID < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的跟进编号"})
			return
		}
	}
	deps := s.deps
	if deps.Store == nil {
		deps.Store = s.store
	}
	toolset := tools.StripApprovalRequired(tools.ForUserContext(r.Context(), deps, u, nil))
	for _, item := range toolset {
		if item.Name != name {
			continue
		}
		if strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" && needsDirectUser(item) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "请使用本人账号处理个人或财务事项"})
			return
		}
		callCtx := r.Context()
		actionKey := ""
		resumingAction := false
		if item.Effect != ai.ToolEffectRead {
			requestKey, keyErr := requestIdempotencyKey(r, true)
			if keyErr != nil {
				writeHTTPActionClaimError(w, keyErr, nil)
				return
			}
			kind := "tool:" + name
			actionPayload := []byte(args)
			if item.NormalizeInput != nil {
				if normalized := item.NormalizeInput(args); len(normalized) > 0 {
					actionPayload = normalized
				}
			}
			receipt, created, claimErr := s.beginHTTPAction(r.Context(), u.ID, kind, actionPayload, requestKey)
			if claimErr != nil || !created && (receipt == nil || receipt.Status == store.ExternalActionCompleted) {
				writeHTTPActionClaimError(w, claimErr, receipt)
				return
			}
			actionKey = receipt.Key
			resumingAction = !created
			callCtx = ai.WithToolInvocationKey(callCtx, actionKey)
		}
		if followupID > 0 {
			// Include the observation in the HTTP idempotency hash above,
			// but never expose a confirmation argument to model tools.
			delete(object, "followup_id")
			args, _ = json.Marshal(object)
			callCtx = tools.WithTaskFollowup(callCtx, followupID)
		}
		result, err := item.Handler(tools.WithResultData(callCtx), args)
		if err != nil {
			if actionKey != "" {
				s.failHTTPAction(r.Context(), actionKey, err)
			}
			slog.Error("HTTP 工具调用失败", "user", u.ID, "tool", name, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "工具执行失败"})
			return
		}
		response := httpToolResponse(result)
		if actionKey != "" {
			// A concurrent retry may reach the inner tool receipt before the
			// request doing the work has settled it. Never publish that transient
			// observation as the definitive result for all future HTTP retries.
			if response["error_type"] == "execution_state_unknown" {
				writeJSON(w, http.StatusConflict, map[string]string{
					"error": "暂时无法确认这次操作的结果，请稍后刷新核对。不要重复提交。",
				})
				return
			}
			var completeErr error
			if resumingAction {
				completeErr = s.completeRecoverableHTTPActionWithResult(r.Context(), actionKey, response)
			} else {
				completeErr = s.completeHTTPActionWithResult(r.Context(), actionKey, response)
			}
			if completeErr != nil {
				slog.Error("HTTP 工具调用完成状态保存失败", "user", u.ID, "tool", name, "err", completeErr)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "工具已执行，但结果状态无法确认；请刷新数据核对"})
				return
			}
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "工具不存在或无权限"})
}

func httpToolResponse(result string) map[string]any {
	response := map[string]any{"result": result}
	if parsed, ok := tools.ParseToolResult(result); ok {
		response["result"] = parsed.Message
		response["status"] = parsed.Status
		response["completion"] = parsed.Completion
		if len(parsed.Data) > 0 {
			response["data"] = parsed.Data
		}
		if parsed.ErrorType != "" {
			response["error_type"] = parsed.ErrorType
		}
	}
	return response
}

func (s *Server) handleAdminWorkflows(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": tools.ListWorkflowTemplates()})
}

func (s *Server) handleAdminStartWorkflow(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var req struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if err := decodeJSON(w, r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name 必填"})
		return
	}
	deps := s.deps
	if deps.Store == nil {
		deps.Store = s.store
	}
	ok, reason, err := tools.CanStartWorkflow(r.Context(), deps, u, req.Name)
	if err != nil {
		slog.Error("校验工作流权限失败", "user", u.ID, "workflow", req.Name, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "校验权限失败"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": reason})
		return
	}
	requestKey, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	payload, _ := json.Marshal(req)
	kind := "workflow:" + strings.TrimSpace(req.Name)
	receipt, created, err := s.beginHTTPAction(r.Context(), u.ID, kind, payload, requestKey)
	if err != nil || !created {
		writeHTTPActionClaimError(w, err, receipt)
		return
	}
	callCtx := ai.WithToolInvocationKey(r.Context(), receipt.Key)
	out, err := tools.StartWorkflow(tools.WithResultData(callCtx), deps, u, req.Name, req.Args)
	if err != nil {
		s.failHTTPAction(r.Context(), receipt.Key, err)
		slog.Error("启动工作流失败", "user", u.ID, "workflow", req.Name, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "启动工作流失败"})
		return
	}
	response := httpToolResponse(out)
	if err := s.completeHTTPActionWithResult(r.Context(), receipt.Key, response); err != nil {
		slog.Error("启动工作流完成状态保存失败", "user", u.ID, "workflow", req.Name, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "工作流已受理，但结果状态无法确认；请刷新数据核对"})
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// engineHealth 返回引擎连续失败数与最近错误，供超管在 /api/admin/ops 看引擎是否挂了。
func (s *Server) engineHealth() map[string]any {
	if s.orch == nil {
		return map[string]any{"configured": false}
	}
	fails, lastErr := s.orch.EngineHealth()
	return map[string]any{
		"configured":        true,
		"consecutive_fails": fails,
		"last_error":        lastErr,
	}
}

func (s *Server) handleMyTasks(w http.ResponseWriter, r *http.Request) {
	s.taskList(w, r, func(ctx context.Context, u *store.User) ([]*store.Task, error) {
		return s.store.TasksOfAssignee(ctx, u.ID, true)
	})
}

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	s.taskList(w, r, func(ctx context.Context, u *store.User) ([]*store.Task, error) {
		return s.store.TasksAwaitingReview(ctx, u.ID)
	})
}

func (s *Server) handleAssigned(w http.ResponseWriter, r *http.Request) {
	s.taskList(w, r, func(ctx context.Context, u *store.User) ([]*store.Task, error) {
		return s.store.TasksOfAssigner(ctx, u.ID)
	})
}

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	params := r.URL.Query()
	status, search := strings.TrimSpace(params.Get("status")), strings.TrimSpace(params.Get("q"))
	switch status {
	case "", "all", store.ScheduleActive, store.ScheduleDone, store.ScheduleCancelled:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的日程状态。"})
		return
	}
	limit, limitErr := boundedQueryInt(params.Get("limit"), 200, 1, 200, "limit")
	offset, offsetErr := boundedQueryInt(params.Get("offset"), 0, 0, 1<<31-1, "offset")
	if limitErr != nil || offsetErr != nil || !utf8.ValidString(search) || utf8.RuneCountInString(search) > 120 || strings.ContainsRune(search, 0) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "每页 1 至 200 条，偏移量非负，搜索词最多 120 字。"})
		return
	}
	items, err := s.store.SchedulePage(r.Context(), u.ID, u.IsSuperadmin, status, search, limit+1, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取定时任务失败"})
		return
	}
	tz := s.deps.TZ
	if tz == nil {
		tz = time.UTC
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	personal := !u.IsWorker && strings.TrimSpace(r.Header.Get("X-Ihtml-User")) == ""
	writeJSON(w, http.StatusOK, map[string]any{
		"schedules": schedulesJSON(items, personal), "has_more": more, "limit": limit, "offset": offset, "timezone": tz.String(),
		"server_time": time.Now().UTC(),
	})
}

func (s *Server) taskList(w http.ResponseWriter, r *http.Request,
	fetch func(context.Context, *store.User) ([]*store.Task, error)) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	ts, err := fetch(r.Context(), u)
	if err != nil {
		slog.Error("任务列表查询失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询失败"})
		return
	}
	tasks, err := s.tasksJSON(r.Context(), ts, u)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务参与者失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

// handleOverview 老板全景（超管专用）。
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	if !u.IsSuperadmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅超管可见"})
		return
	}
	ctx := r.Context()
	stats, err := s.store.GlobalTaskStats(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询失败"})
		return
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询失败"})
		return
	}
	counts, err := s.store.ProjectTaskCounts(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询失败"})
		return
	}
	overdue, err := s.store.OverdueTasks(ctx, 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询失败"})
		return
	}
	type projJSON struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Status   string `json:"status"`
		Open     int64  `json:"open"`
		Awaiting int64  `json:"awaiting"`
		Accepted int64  `json:"accepted"`
	}
	pjs := make([]projJSON, 0, len(projects))
	for _, p := range projects {
		c := counts[p.ID]
		pjs = append(pjs, projJSON{ID: p.ID, Name: p.Name, Status: p.Status,
			Open: c.Open, Awaiting: c.Awaiting, Accepted: c.Accepted})
	}
	overdueJSON, err := s.tasksJSON(ctx, overdue, u)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务参与者失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stats": map[string]int64{
			"open": stats.Open, "awaiting_input": stats.AwaitingInput, "overdue": stats.Overdue,
			"awaiting": stats.Awaiting, "done_week": stats.DoneSince,
		},
		"projects": pjs,
		"overdue":  overdueJSON,
	})
}

// taskJSON 任务的对外表示（带人名，前端免二次查询）。
type taskJSON struct {
	latestProgressAuthor  int64
	DependencyCount       int                     `json:"dependency_count,omitempty"`
	RemainingDependencies int                     `json:"remaining_dependencies,omitempty"`
	ID                    int64                   `json:"id"`
	ProjectID             int64                   `json:"project_id"`
	ParentID              *int64                  `json:"parent_id,omitempty"`
	Title                 string                  `json:"title"`
	Goal                  string                  `json:"goal,omitempty"`
	Description           string                  `json:"description,omitempty"`
	Acceptance            string                  `json:"acceptance,omitempty"`
	Kind                  string                  `json:"kind"`
	Status                string                  `json:"status"`
	Revision              int64                   `json:"revision"`
	Priority              string                  `json:"priority"`
	Deadline              *time.Time              `json:"deadline,omitempty"`
	CreatedAt             time.Time               `json:"created_at"`
	UpdatedAt             time.Time               `json:"updated_at"`
	AssignerID            int64                   `json:"assigner_id"`
	AssignerName          string                  `json:"assigner_name"`
	AssigneeID            int64                   `json:"assignee_id"`
	AssigneeName          string                  `json:"assignee_name"`
	Participants          []store.TaskParticipant `json:"participants"`
	SubmittedBy           *int64                  `json:"submitted_by,omitempty"`
	SubmittedByName       string                  `json:"submitted_by_name,omitempty"`
	SubmittedAt           *time.Time              `json:"submitted_at,omitempty"`
	CancelReason          string                  `json:"cancel_reason,omitempty"`
	CancelledAt           *time.Time              `json:"cancelled_at,omitempty"`
	SupersededBy          *int64                  `json:"superseded_by,omitempty"`
	NudgeCount            int64                   `json:"nudge_count,omitempty"`
	Execution             *workerRunJSON          `json:"execution,omitempty"`
	LatestProgressID      int64                   `json:"latest_progress_id,omitempty"`
	LastRejection         *store.TaskActivityNote `json:"last_rejection,omitempty"`
	LatestProgress        string                  `json:"latest_progress,omitempty"`
	LatestProgressAt      *time.Time              `json:"latest_progress_at,omitempty"`
}

type workerRunJSON struct {
	DispatchPaused   bool            `json:"dispatch_paused,omitempty"`
	DispatchVersion  string          `json:"dispatch_version,omitempty"`
	DispatchActions  []string        `json:"dispatch_actions,omitempty"`
	ID               int64           `json:"id"`
	TaskID           *int64          `json:"task_id,omitempty"`
	TaskRevision     *int64          `json:"task_revision,omitempty"`
	WorkerID         int64           `json:"worker_id"`
	WorkerName       string          `json:"worker_name,omitempty"`
	RequestedBy      int64           `json:"requested_by"`
	RequestedByName  string          `json:"requested_by_name,omitempty"`
	Executor         string          `json:"executor"`
	EvidenceScope    string          `json:"evidence_scope"`
	ResultRequired   bool            `json:"result_required"`
	ResultHandler    string          `json:"result_handler,omitempty"`
	ResultSchema     json.RawMessage `json:"result_schema,omitempty"`
	StructuredResult json.RawMessage `json:"structured_result,omitempty"`
	Title            string          `json:"title"`
	ScopeKey         string          `json:"scope_key,omitempty"`
	ScopeTitle       string          `json:"scope_title,omitempty"`
	Status           string          `json:"status"`
	Outcome          string          `json:"outcome,omitempty"`
	ExitCode         *int            `json:"exit_code,omitempty"`
	Attempts         int             `json:"attempts"`
	Failures         int             `json:"failures"`
	AvailableAt      time.Time       `json:"available_at"`
	LastError        string          `json:"last_error,omitempty"`
	Summary          string          `json:"summary,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	CompletedAt      *time.Time      `json:"completed_at,omitempty"`
}

func toWorkerRunJSON(run *store.WorkerRun) workerRunJSON {
	return workerRunJSON{
		ID: run.ID, TaskID: run.TaskID, TaskRevision: run.TaskRevision, WorkerID: run.WorkerID, RequestedBy: run.RequestedBy,
		Executor: string(run.Executor), EvidenceScope: string(run.Executor.EvidenceScope()), Title: run.Title,
		ResultRequired: run.ResultRequired, ResultHandler: run.ResultHandler, ResultSchema: run.ResultSchema,
		StructuredResult: run.StructuredResult,
		ScopeKey:         run.ScopeKey, ScopeTitle: run.ScopeTitle, Status: run.Status,
		Outcome: run.Outcome, ExitCode: run.ExitCode, Attempts: run.Attempts, Failures: run.Failures, AvailableAt: run.AvailableAt,
		LastError: run.LastError, Summary: run.Summary, CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
		CompletedAt: run.CompletedAt, DispatchPaused: run.Paused(),
	}
}

func (s *Server) tasksJSON(ctx context.Context, ts []*store.Task, viewer *store.User) ([]taskJSON, error) {
	taskIDs := make([]int64, 0, len(ts))
	for _, task := range ts {
		taskIDs = append(taskIDs, task.ID)
	}
	participants, err := s.store.TaskParticipantsForTasks(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	latestProgress, feedback, err := s.store.LatestTaskUpdates(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	latestRuns, err := s.store.LatestWorkerRunsForTasks(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, 2*len(ts))
	for _, t := range ts {
		ids = append(ids, t.AssigneeID, t.AssignerID)
		if note, ok := feedback[t.ID]; ok {
			ids = append(ids, note.AuthorID)
		}
		if t.SubmittedBy != nil {
			ids = append(ids, *t.SubmittedBy)
		}
		if run := latestRuns[t.ID]; run != nil {
			ids = append(ids, run.WorkerID, run.RequestedBy)
		}
	}
	names, err := s.store.UserNamesByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]taskJSON, 0, len(ts))
	for _, t := range ts {
		taskParticipants := participants[t.ID]
		if taskParticipants == nil {
			taskParticipants = []store.TaskParticipant{}
		}
		submittedByName := ""
		if t.SubmittedBy != nil {
			submittedByName = names[*t.SubmittedBy]
		}
		var rejection *store.TaskActivityNote
		if note, ok := feedback[t.ID]; ok && t.Status != store.TaskAccepted && t.Status != store.TaskCancelled && t.Status != store.TaskSplit {
			rejection = &store.TaskActivityNote{ID: note.ID, Author: names[note.AuthorID], Content: boundedWorkerText(note.Content, store.ReviewFeedbackRunes), CreatedAt: note.CreatedAt}
		}
		var latest string
		var latestAt *time.Time
		if progress, ok := latestProgress[t.ID]; ok {
			latest = truncateRunes(progress.Content, 4000)
			at := progress.CreatedAt
			latestAt = &at
		}
		out = append(out, taskJSON{
			ID: t.ID, ProjectID: t.ProjectID, ParentID: t.ParentID,
			Title: t.Title, Goal: t.Goal, Description: t.Description, Acceptance: t.Acceptance,
			Kind:     t.Kind,
			Status:   t.Status,
			Revision: t.Revision,
			Priority: t.Priority, Deadline: t.Deadline, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
			AssignerID: t.AssignerID, AssignerName: names[t.AssignerID],
			AssigneeID: t.AssigneeID, AssigneeName: names[t.AssigneeID],
			Participants: taskParticipants, SubmittedBy: t.SubmittedBy, SubmittedByName: submittedByName, SubmittedAt: t.SubmittedAt,
			CancelReason: t.CancelReason, CancelledAt: t.CancelledAt, SupersededBy: t.SupersededBy,
			NudgeCount:           t.NudgeCount,
			latestProgressAuthor: latestProgress[t.ID].AuthorID, LatestProgressID: latestProgress[t.ID].ID, LatestProgress: latest, LatestProgressAt: latestAt, LastRejection: rejection,
		})
		if run := latestRuns[t.ID]; run != nil {
			value := toWorkerRunJSON(run)
			state := run.Dispatch(t, viewer, time.Now())
			if actions := state.Actions(); len(actions) > 0 {
				value.DispatchActions = actions
				value.DispatchVersion = state.Version
			}
			value.WorkerName = names[run.WorkerID]
			value.RequestedByName = names[run.RequestedBy]
			out[len(out)-1].Execution = &value
		}
	}
	return out, nil
}

type scheduleJSON struct {
	ID              int64      `json:"id"`
	Generation      int64      `json:"occurrence_generation"`
	LastDelivery    string     `json:"last_delivery,omitempty"`
	DeliveryIssue   string     `json:"last_delivery_issue,omitempty"`
	UserID          int64      `json:"user_id"`
	ReceiverName    string     `json:"receiver_name"`
	CreatedBy       int64      `json:"created_by"`
	CreatorName     string     `json:"creator_name"`
	Target          string     `json:"target"`
	TargetsViewer   bool       `json:"targets_viewer"`
	DeliveryEnabled bool       `json:"delivery_enabled"`
	RecipientPolicy string     `json:"recipient_policy"`
	Mode            string     `json:"mode"`
	Kind            string     `json:"kind"`
	Message         string     `json:"message"`
	Title           string     `json:"title,omitempty"`
	SourceKind      string     `json:"source_kind,omitempty"`
	SourceKey       string     `json:"source_key,omitempty"`
	FireAt          time.Time  `json:"fire_at"`
	DailyAt         string     `json:"daily_at,omitempty"`
	Weekdays        string     `json:"weekdays,omitempty"`
	IntervalS       int64      `json:"interval_s,omitempty"`
	Status          string     `json:"status"`
	LastFired       *time.Time `json:"last_fired,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

func schedulesJSON(items []store.ScheduleView, personal bool) []scheduleJSON {
	out := make([]scheduleJSON, 0, len(items))
	for _, sc := range items {
		var issue string
		if personal && (sc.LastDelivery == "failed" || sc.LastDelivery == "suppressed") {
			issue = sc.DeliveryIssue
		}
		out = append(out, scheduleJSON{
			Generation: sc.OccurrenceGeneration, LastDelivery: sc.LastDelivery, DeliveryIssue: issue,
			ID: sc.ID, UserID: sc.UserID, ReceiverName: sc.ReceiverName,
			CreatedBy: sc.CreatedBy, CreatorName: sc.CreatorName, Target: sc.Target,
			TargetsViewer: sc.TargetsViewer, DeliveryEnabled: sc.DeliveryEnabled, RecipientPolicy: sc.RecipientPolicy,
			Mode: sc.Mode, Kind: sc.Kind, Message: sc.Message, Title: sc.Title,
			SourceKind: sc.SourceKind, SourceKey: sc.SourceKey, FireAt: sc.FireAt,
			DailyAt: sc.DailyAt, Weekdays: sc.Weekdays, IntervalS: sc.IntervalS,
			Status: sc.Status, LastFired: sc.LastFired, CreatedAt: sc.CreatedAt,
		})
	}
	return out
}

// --- AI 员工（worker）接口 ---

const (
	workerKnowledgeHits          = 4
	workerHistoryEntries         = 10 // 领取任务时随带的最近过程记录条数（返工时含打回理由）
	workerContextLineRunes       = 1800
	workerContextTotalRunes      = 16000
	workerHistoryLineRunes       = 2000
	workerHistoryTotalRunes      = 12000
	workerContextEnrichmentLimit = 5 * time.Second
)

type workerFileJSON struct {
	fileJSON
	Kind    string `json:"kind,omitempty"`
	Caption string `json:"caption,omitempty"`
}

type workerSessionJSON struct {
	ID                       int64  `json:"id"`
	Engine                   string `json:"engine"`
	ScopeType                string `json:"scope_type"`
	ScopeKey                 string `json:"scope_key"`
	Title                    string `json:"title"`
	Workdir                  string `json:"workdir,omitempty"`
	EngineSessionRef         string `json:"engine_session_ref,omitempty"`
	EngineRuntimeFingerprint string `json:"engine_runtime_fingerprint,omitempty"`
	Summary                  string `json:"summary,omitempty"`
}

// requireWorker 认证并要求是 worker 用户。
func (s *Server) requireWorker(w http.ResponseWriter, r *http.Request) *store.User {
	u := s.requireUser(w, r)
	if u == nil {
		return nil
	}
	if !u.IsWorker {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅 AI 员工令牌可用"})
		return nil
	}
	return u
}

// handleWorkerBind 用一次性绑定码兑换 Worker Access Token。
// 无需认证——绑定码本身就是凭据（短时效、一次一用、哈希落库）。
// 这样长期 token 只出现在工作机与本响应，绝不进入聊天与会话历史。
func (s *Server) handleWorkerBind(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code        string `json:"code"`
		AccessToken string `json:"access_token"`
	}
	if err := decodeJSON(w, r, &req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "code 必填"})
		return
	}
	u, token, err := s.store.RedeemWorkerBindCodeWithToken(r.Context(), strings.TrimSpace(req.Code), req.AccessToken)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "绑定码无效或已过期，请让超管重新签发"})
		return
	}
	if errors.Is(err, store.ErrConflict) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_token 格式无效"})
		return
	}
	if err != nil {
		slog.Error("worker 绑定码兑换失败", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "兑换失败"})
		return
	}
	slog.Info("worker 绑定码兑换成功", "worker", u.ID)
	// Redemption can finish before the client starts. Only the connection and heartbeats establish presence.
	if u.OwnerID != nil && s.bus != nil {
		s.bus.EnqueueOnce(fmt.Sprintf("worker-bind:%d:%s", u.ID, payloadHash([]byte(token))), "AI员工已绑定", *u.OwnerID,
			fmt.Sprintf("AI 员工「%s」已完成绑定。请在「AI 员工」查看实时连接和心跳，确认工作机是否在线。", u.Name), false)
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "worker_id": u.ID, "worker_name": u.Name})
}

func (s *Server) handleWorkerCapabilities(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		Engine       string          `json:"engine"`
		CLIName      string          `json:"cli_name"`
		CLIVersion   string          `json:"cli_version"`
		OS           string          `json:"os"`
		Arch         string          `json:"arch"`
		Hostname     string          `json:"hostname"`
		Workdir      string          `json:"workdir"`
		Capabilities []string        `json:"capabilities"`
		Metadata     json.RawMessage `json:"metadata"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON 无效"})
		return
	}
	cap, err := s.store.UpsertWorkerCapability(r.Context(), store.WorkerCapabilityInput{
		WorkerID: u.ID, Engine: req.Engine, CLIName: req.CLIName, CLIVersion: req.CLIVersion,
		OS: req.OS, Arch: req.Arch, Hostname: req.Hostname, Workdir: req.Workdir,
		Capabilities: req.Capabilities, Metadata: req.Metadata,
	})
	if err != nil {
		slog.Warn("worker 能力上报失败", "worker", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存能力失败"})
		return
	}
	_ = s.store.WorkerHeartbeat(r.Context(), u.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated_at": cap.UpdatedAt})
}

// llmProxyTimeout 单次上游模型调用的默认墙钟上限（agent 步长在 worker 侧另有控制）。
const llmProxyTimeout = 5 * time.Minute

// llmProxyBodyLimit 请求体上限：agent 对话记录会随步数增长，给足余量。
const llmProxyBodyLimit = 4 << 20

// llmProxyConcurrency 同时在途的上游模型调用上限（多 worker 同跑内置智能体时排队）。
const llmProxyConcurrency = 8

// workerResponsesProxyBodyLimit covers long Codex contexts while retaining a
// hard boundary before the request is materialized for model pinning.
const workerResponsesProxyBodyLimit = 32 << 20

const workerOpenAIProxyBasePath = "/api/worker/openai/v1"

type workerEngineRuntimeJSON struct {
	Engine  string `json:"engine"`
	Source  string `json:"source"`
	Model   string `json:"model"`
	BaseURL string `json:"base_url"`
	WireAPI string `json:"wire_api"`
}

func (s *Server) llmSemaphore() chan struct{} {
	s.llmMu.Lock()
	defer s.llmMu.Unlock()
	if s.llmSem == nil {
		s.llmSem = make(chan struct{}, llmProxyConcurrency)
	}
	return s.llmSem
}

// Worker routes describe configuration only. They never run a model or
// reveal an upstream endpoint. Empty base_url keeps the existing opt-out.
type workerModelRoute struct {
	Configured        bool   `json:"configured"`
	Detail            string `json:"detail"`
	Model             string `json:"model,omitempty"`
	WireAPI           string `json:"wire_api,omitempty"`
	RequiresResponses bool   `json:"requires_responses,omitempty"`
}

const workerUpgradeHint = "当前模型需要 Responses 工具调用。请更新 nbco-worker 并重启，Codex 和 Claude 工作机也需要新版客户端完成独立验收。"

func (s *Server) workerUsesResponses(model string) bool {
	return s.llmProvider() == config.ProviderOpenAI &&
		(s.llm.OpenAIAPI == "responses" || workerproto.RequiresResponsesTools(model))
}

func (s *Server) workerRoute(engine, model string) workerModelRoute {
	switch {
	case strings.TrimSpace(s.llm.BaseURL) == "":
		return workerModelRoute{Detail: "未开启中枢模型通道。如需启用，请在中枢设置 ai.base_url 并重启。"}
	case strings.TrimSpace(model) == "":
		return workerModelRoute{Detail: "请先在中枢配置对话模型 ai.model。"}
	case engine == "codex" && s.llmProvider() != config.ProviderOpenAI:
		return workerModelRoute{Detail: "中枢模式需要支持 Responses 的 OpenAI 兼容服务。也可在工作机上设置 model_source 为 local。"}
	case engine == "codex":
		return workerModelRoute{Configured: true, Model: model, WireAPI: "responses", Detail: "通过中枢使用 Responses。"}
	case s.llmProvider() == config.ProviderClaude:
		return workerModelRoute{Configured: true, Model: model, WireAPI: "chat_completions", Detail: "通过中枢使用 Claude Messages 接口。"}
	case s.llmProvider() != config.ProviderOpenAI:
		return workerModelRoute{Detail: "内置智能体需要 OpenAI 兼容或 Claude 模型。"}
	case s.workerUsesResponses(model):
		return workerModelRoute{Configured: true, Model: model, WireAPI: "responses", Detail: "内置执行和独立验收使用 Responses。",
			RequiresResponses: workerproto.RequiresResponsesTools(model)}
	default:
		return workerModelRoute{Configured: true, Model: model, WireAPI: "chat_completions", Detail: "通过中枢使用 Chat Completions 工具调用。"}
	}
}

// handleWorkerRuntime advertises a credential-free runtime descriptor. Stock
// Codex workers use this on every claimed run, so a central model switch also
// rotates incompatible native sessions without copying the upstream API key to
// each worker machine.
func (s *Server) handleWorkerRuntime(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.requireWorker(w, r) == nil {
		return
	}
	engine := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("engine")))
	if engine != "codex" && engine != "builtin" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "中枢运行时支持 codex 和 builtin"})
		return
	}
	model := s.runtimeLLMModel(r.Context())
	route := s.workerRoute(engine, model)
	if !route.Configured {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": route.Detail})
		return
	}
	if engine == "builtin" {
		if route.WireAPI == "responses" && r.URL.Query().Get("responses") == "v1" {
			writeJSON(w, http.StatusOK, workerEngineRuntimeJSON{
				Engine: engine, Source: "central", Model: model, BaseURL: workerproto.ManagedResponsesPath, WireAPI: route.WireAPI,
			})
			return
		}
		if route.RequiresResponses {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": workerUpgradeHint})
			return
		}
		writeJSON(w, http.StatusOK, workerEngineRuntimeJSON{
			Engine: engine, Source: "central", Model: model, BaseURL: "/api/worker/llm", WireAPI: "chat_completions",
		})
		return
	}
	writeJSON(w, http.StatusOK, workerEngineRuntimeJSON{
		Engine: "codex", Source: "central", Model: model,
		BaseURL: workerOpenAIProxyBasePath, WireAPI: "responses",
	})
}

func (s *Server) handleWorkerOpenAIResponses(w http.ResponseWriter, r *http.Request) {
	if s.requireWorker(w, r) == nil {
		return
	}
	s.proxyWorkerOpenAIResponses(w, r, "/responses")
}

func (s *Server) handleWorkerOpenAIResponsesCompact(w http.ResponseWriter, r *http.Request) {
	if s.requireWorker(w, r) == nil {
		return
	}
	s.proxyWorkerOpenAIResponses(w, r, "/responses/compact")
}

// proxyWorkerOpenAIResponses is the central model boundary for Codex PTY
// sessions. The worker authenticates with its own token; this method replaces
// that credential with the hub's upstream key, pins the current model and
// streams the Responses API back without buffering the generated event stream.
func (s *Server) proxyWorkerOpenAIResponses(w http.ResponseWriter, r *http.Request, endpoint string) {
	model := s.runtimeLLMModel(r.Context())
	if s.llmProvider() != config.ProviderOpenAI || strings.TrimSpace(s.llm.BaseURL) == "" || strings.TrimSpace(model) == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "中枢 OpenAI Responses 模型不可用"})
		return
	}
	var body map[string]any
	if err := decodeJSONLimit(w, r, &body, workerResponsesProxyBodyLimit); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Responses 请求体须是单个 JSON 对象"})
		return
	}
	if body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Responses 请求体须是 JSON 对象"})
		return
	}
	body["model"] = model
	if endpoint == "/responses" {
		s.applyWorkerResponsesBudget(body, model)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Responses 请求体无法规范化"})
		return
	}

	sem := s.llmSemaphore()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-r.Context().Done():
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.llmTimeout())
	defer cancel()
	upstreamURL := strings.TrimRight(s.llm.BaseURL, "/") + endpoint
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL, bytes.NewReader(encoded))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "构造中枢模型请求失败"})
		return
	}
	upstream.Header = r.Header.Clone()
	stripProxyRequestCredentials(upstream.Header)
	upstream.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(s.llm.APIKey); key != "" {
		upstream.Header.Set("Authorization", "Bearer "+key)
	}
	started := time.Now()
	proxyClient := &http.Client{
		Transport: http.DefaultTransport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("模型代理不跟随上游重定向")
		},
	}
	resp, err := proxyClient.Do(upstream)
	if err != nil {
		slog.Warn("worker Responses 代理上游失败", "endpoint", endpoint, "model", model, "dur", time.Since(started).Round(time.Millisecond), "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "中枢模型服务不可达"})
		return
	}
	defer resp.Body.Close()
	copyProxyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	copyErr := copyResponseStream(w, resp.Body)
	if copyErr != nil && r.Context().Err() == nil {
		slog.Warn("worker Responses 代理流中断", "endpoint", endpoint, "model", model, "status", resp.StatusCode,
			"dur", time.Since(started).Round(time.Millisecond), "err", copyErr)
		return
	}
	if resp.StatusCode >= http.StatusBadRequest {
		slog.Warn("worker Responses 代理上游拒绝", "endpoint", endpoint, "model", model, "status", resp.StatusCode,
			"dur", time.Since(started).Round(time.Millisecond))
	} else {
		slog.Info("worker Responses 代理完成", "endpoint", endpoint, "model", model, "status", resp.StatusCode,
			"dur", time.Since(started).Round(time.Millisecond))
	}
}

func stripProxyRequestCredentials(header http.Header) {
	for _, name := range []string{
		"Authorization", "Cookie", "Proxy-Authorization", "Connection", "Proxy-Connection",
		"Keep-Alive", "Transfer-Encoding", "Upgrade", "TE", "Trailer", "Content-Length",
		"Accept-Encoding",
		"X-Api-Key", "OpenAI-Organization", "OpenAI-Project",
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
	} {
		header.Del(name)
	}
}

func copyProxyResponseHeaders(dst, src http.Header) {
	for _, name := range []string{
		"Content-Type", "Cache-Control", "OpenAI-Request-ID", "Request-ID", "X-Request-ID",
		"X-Ratelimit-Limit-Requests", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests",
		"X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens",
	} {
		for _, value := range src.Values(name) {
			dst.Add(name, value)
		}
	}
}

func copyResponseStream(dst http.ResponseWriter, src io.Reader) error {
	buf := make([]byte, 32<<10)
	flusher, _ := dst.(http.Flusher)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// handleWorkerLLM gives the worker agent and reviewer the same claim, replay
// and usage guarantees on both transports. Native Responses stays native.
func (s *Server) handleWorkerLLM(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	requestID, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	model := s.runtimeLLMModel(r.Context())
	if strings.TrimSpace(s.llm.BaseURL) == "" || strings.TrimSpace(model) == "" {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": s.workerRoute("builtin", model).Detail})
		return
	}
	provider := s.llmProvider()
	native := r.URL.Path == workerproto.ManagedResponsesPath
	if native && !s.workerUsesResponses(model) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "中枢当前未启用工作机 Responses 通道，请重新检查模型配置"})
		return
	}
	if provider != config.ProviderClaude && provider != config.ProviderOpenAI {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "中枢未配置可用模型 provider，内置智能体不可用"})
		return
	}
	// 限并发排队：worker 客户端超时富余（6 分钟），排队优于打爆上游。
	sem := s.llmSemaphore()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-r.Context().Done():
		return
	}
	var body map[string]any
	if err := decodeJSONLimit(w, r, &body, llmProxyBodyLimit); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体须是 JSON 对象"})
		return
	}
	if body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体须是 JSON 对象"})
		return
	}
	if native && !validWorkerResponsesBody(body) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "需要无状态的 Responses input 和本地函数工具"})
		return
	}
	requestBody, err := json.Marshal(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无法规范化"})
		return
	}
	var lease *store.WorkerModelLease
	runHeader, claim := r.Header.Get("X-Nbco-Run-Id"), r.Header.Get("X-Nbco-Claim-Id")
	var runID int64
	if native {
		// Keep the legacy hash stable and prevent cross-protocol replay.
		requestBody = append([]byte("responses:v1\n"), requestBody...)
	}
	if native || runHeader != "" || claim != "" {
		var parseErr error
		runID, parseErr = strconv.ParseInt(runHeader, 10, 64)
		if parseErr != nil || runID <= 0 || claim == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模型请求缺少有效的执行信息"})
			return
		}
		lease, err = s.store.ActiveWorkerModelLease(r.Context(), runID, u.ID, claim)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法核对执行状态"})
			return
		}
		// Bind retries to the same attempt without forwarding lease data.
		requestBody = append(fmt.Appendf(nil, "attempt:%d\n", lease.AttemptID), requestBody...)
	}
	call, created, err := s.store.BeginWorkerLLMCall(r.Context(), u.ID, requestID, payloadHash(requestBody))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrConflict):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Idempotency-Key 已用于另一份模型请求"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法登记模型请求"})
		}
		return
	}
	if !created {
		switch call.Status {
		case store.WorkerLLMCallCompleted:
			if call.HTTPStatus == nil {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "模型请求已完成但缓存状态不完整"})
				return
			}
			writeWorkerLLMResponse(w, *call.HTTPStatus, call.Response)
		case store.WorkerLLMCallFailed:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "该模型请求此前失败；为避免重复上游调用不会自动重放"})
		default:
			writeJSON(w, http.StatusConflict, map[string]string{"error": "该模型请求已越过上游执行边界，最终状态暂时无法确认"})
		}
		return
	}
	body["model"] = model  // 服务端钉死，防 worker 指定任意模型
	body["stream"] = false // 管道不透传流式
	if native {
		body["store"] = false
		body["include"] = []string{"reasoning.encrypted_content"}
		body["parallel_tool_calls"] = false
		s.applyWorkerResponsesBudget(body, model)
	} else {
		s.applyWorkerLLMBudget(body)
	}

	var out []byte
	var status int
	err = nil
	switch {
	case native:
		status, out, err = s.postWorkerOpenAI(r.Context(), "/responses", body)
	case provider == config.ProviderClaude:
		status, out, err = s.callWorkerLLMClaude(r.Context(), model, body)
	case provider == config.ProviderOpenAI:
		status, out, err = s.callWorkerLLMOpenAI(r.Context(), model, body)
	}
	if err != nil {
		safeErr := textfmt.RedactSecrets(err.Error())
		slog.Warn("worker llm 管道上游失败", "worker", u.ID, "provider", provider, "err", safeErr)
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		if markErr := s.store.FailWorkerLLMCall(ackCtx, u.ID, requestID, safeErr); markErr != nil {
			slog.Warn("worker llm 失败状态保存失败", "worker", u.ID, "request_id_hash", payloadHash([]byte(requestID)), "err", markErr)
		}
		cancel()
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": safeErr})
		return
	}
	if status != http.StatusOK {
		slog.Warn("worker llm 管道上游非 200", "worker", u.ID, "provider", provider, "status", status)
	}
	if len(out) > llmProxyBodyLimit*2 {
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		_ = s.store.FailWorkerLLMCall(ackCtx, u.ID, requestID, "上游响应超出大小上限")
		cancel()
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "上游响应超出大小上限"})
		return
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	if cacheErr := s.store.CompleteWorkerLLMCall(ackCtx, u.ID, requestID, status, out); cacheErr != nil {
		// The model call already happened. Returning its response lets the active
		// worker continue, while the durable started row prevents a later replay.
		slog.Error("worker llm 响应缓存失败", "worker", u.ID, "request_id_hash", payloadHash([]byte(requestID)), "err", cacheErr)
	}
	cancel()
	if status == http.StatusOK {
		// 用量落库含两次目标归因查询，异步执行：不阻塞 worker 拿响应（热路径），
		// 失败不阻断业务。用独立 context，响应已返回后仍能完成。
		recordWorkerLLMUsageAsync(s.store, u.ID, model, bytes.Clone(out), lease)
		// A model turn can outlast a cancellation or reassignment. Account for
		// the completed call, but don't deliver a new command to a stale lease.
		if lease != nil {
			if _, err := s.store.ActiveWorkerModelLease(r.Context(), runID, u.ID, claim); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					writeJSON(w, http.StatusConflict, map[string]string{"error": "执行已取消或重新分配"})
				} else {
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "暂时无法核对执行状态"})
				}
				return
			}
		}
	}
	writeWorkerLLMResponse(w, status, out)
}

func writeWorkerLLMResponse(w http.ResponseWriter, status int, body []byte) {
	if status < 100 || status > 599 {
		status = http.StatusBadGateway
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func recordWorkerLLMUsageAsync(st *store.Store, userID int64, model string, out []byte, lease *store.WorkerModelLease) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("worker LLM 用量记录 panic 已恢复", "worker", userID, "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		recordWorkerLLMUsage(ctx, st, userID, model, out, lease)
	}()
}

// Unlike Codex's general streaming proxy, managed calls carry a complete
// local transcript. Hosted tools, remote conversation IDs, persistent storage
// and overrides of central settings are outside this protocol.
func validWorkerResponsesBody(body map[string]any) bool {
	input, _ := body["input"].([]any)
	tools, _ := body["tools"].([]any)
	if len(body) != 2 || len(input) == 0 || len(tools) == 0 {
		return false
	}
	for _, raw := range input {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "message", "reasoning", "function_call", "function_call_output":
		default:
			return false
		}
	}
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		name, _ := tool["name"].(string)
		if tool["type"] != "function" || strings.TrimSpace(name) == "" {
			return false
		}
	}
	return true
}

func (s *Server) callWorkerLLMOpenAI(ctx context.Context, model string, body map[string]any) (int, []byte, error) {
	if workerproto.RequiresResponsesTools(model) {
		tools, _ := body["tools"].([]any)
		functions, _ := body["functions"].([]any)
		hasTools := len(tools) > 0 || len(functions) > 0
		messages, _ := body["messages"].([]any)
		for _, message := range messages {
			m, _ := message.(map[string]any)
			calls, _ := m["tool_calls"].([]any)
			hasTools = hasTools || m["role"] == "tool" || m["role"] == "function" || len(calls) > 0 || m["function_call"] != nil
		}
		if hasTools {
			out, _ := json.Marshal(map[string]any{"error": map[string]string{
				"message": workerUpgradeHint,
				"type":    "invalid_request_error", "code": "responses_required",
			}})
			return http.StatusBadRequest, out, nil
		}
	}
	if effort, ok := body["reasoning_effort"].(string); ok {
		body["reasoning_effort"] = config.OpenAIReasoningEffort(model, effort)
	}
	return s.postWorkerOpenAI(ctx, "/chat/completions", body)
}

func (s *Server) postWorkerOpenAI(ctx context.Context, endpoint string, body map[string]any) (int, []byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("请求体无法序列化")
	}
	ctx, cancel := context.WithTimeout(ctx, s.llmTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(s.llm.BaseURL, "/")+endpoint, bytes.NewReader(buf))
	if err != nil {
		return 0, nil, fmt.Errorf("构造上游请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	if s.llm.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.llm.APIKey)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("上游模型服务不可达")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, nil, fmt.Errorf("中枢模型地址返回重定向，请核对 ai.base_url")
	}
	if endpoint == "/responses" && resp.StatusCode != http.StatusOK {
		// Provider errors may echo credentials, request input or encrypted state.
		return resp.StatusCode, fmt.Appendf(nil, `{"error":"Responses 请求失败 (HTTP %d)，请核对中枢模型和服务商配置"}`, resp.StatusCode), nil
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, llmProxyBodyLimit*2+1))
	if err != nil {
		return 0, nil, fmt.Errorf("读取上游响应失败")
	}
	return resp.StatusCode, out, nil
}

func (s *Server) callWorkerLLMClaude(ctx context.Context, model string, body map[string]any) (int, []byte, error) {
	reqBody, err := openAIWorkerBodyToClaude(body, model, s.llmMaxTokens())
	if err != nil {
		return 0, nil, err
	}
	buf, err := json.Marshal(reqBody)
	if err != nil {
		return 0, nil, fmt.Errorf("请求体无法序列化")
	}
	ctx, cancel := context.WithTimeout(ctx, s.llmTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(strings.TrimRight(s.llm.BaseURL, "/"), "/v1")+"/v1/messages", bytes.NewReader(buf))
	if err != nil {
		return 0, nil, fmt.Errorf("构造上游请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	if s.llm.APIKey != "" {
		req.Header.Set("X-API-Key", s.llm.APIKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("上游模型服务不可达")
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, llmProxyBodyLimit*2+1))
	if err != nil {
		return 0, nil, fmt.Errorf("读取上游响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, out, nil
	}
	converted, err := claudeWorkerRespToOpenAI(out)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, converted, nil
}

func (s *Server) llmProvider() string {
	p := strings.TrimSpace(s.llm.Provider)
	if p == "" {
		return config.ProviderOpenAI
	}
	return p
}

func (s *Server) llmTimeout() time.Duration {
	if s.llm.TimeoutMS <= 0 {
		return llmProxyTimeout
	}
	return time.Duration(s.llm.TimeoutMS) * time.Millisecond
}

func (s *Server) llmMaxTokens() int {
	budget, _ := s.llmOutputBudget()
	return budget
}

func (s *Server) llmOutputBudget() (int, string) {
	if s.llm.MaxCompletionTokens > 0 {
		return s.llm.MaxCompletionTokens, "max_completion_tokens"
	}
	if s.llm.MaxTokens > 0 {
		return s.llm.MaxTokens, "max_tokens"
	}
	return 4096, "max_tokens"
}

func (s *Server) applyWorkerLLMBudget(body map[string]any) {
	if body == nil {
		return
	}
	if s.llm.MaxCompletionTokens > 0 {
		body["max_completion_tokens"] = s.llm.MaxCompletionTokens
		delete(body, "max_tokens")
	} else if s.llm.MaxTokens > 0 {
		body["max_tokens"] = s.llm.MaxTokens
	}
	if effort := strings.TrimSpace(s.llm.ReasoningEffort); effort != "" {
		body["reasoning_effort"] = effort
	}
}

func (s *Server) applyWorkerResponsesBudget(body map[string]any, model string) {
	if s.llm.MaxCompletionTokens > 0 || s.llm.MaxTokens > 0 {
		budget, _ := s.llmOutputBudget()
		body["max_output_tokens"] = budget
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	effort, _ := reasoning["effort"].(string)
	if central := strings.TrimSpace(s.llm.ReasoningEffort); central != "" {
		effort = central
	}
	if effort != "" {
		if reasoning == nil {
			reasoning = map[string]any{}
		}
		reasoning["effort"] = config.OpenAIReasoningEffort(model, effort)
		body["reasoning"] = reasoning
	}
}

func recordWorkerLLMUsage(ctx context.Context, st *store.Store, userID int64, model string, out []byte, lease *store.WorkerModelLease) {
	if st == nil {
		return
	}
	var meta struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			InputTokens      int64 `json:"input_tokens"`
			OutputTokens     int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(out, &meta) != nil {
		return
	}
	in := meta.Usage.PromptTokens
	if in == 0 {
		in = meta.Usage.InputTokens
	}
	outTok := meta.Usage.CompletionTokens
	if outTok == 0 {
		outTok = meta.Usage.OutputTokens
	}
	if in == 0 && outTok == 0 {
		return
	}
	var goalID, taskID, attemptID *int64
	if lease != nil {
		taskID, attemptID = lease.TaskID, &lease.AttemptID
	} else {
		// Legacy goal reporting only. Never guess a release from the latest task.
		var err error
		taskID, err = st.LatestWorkerTaskID(ctx, userID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Warn("worker llm 取最近任务失败", "worker", userID, "err", err)
		}
	}
	if taskID != nil {
		gid, gerr := st.GoalIDOfTask(ctx, *taskID)
		if gerr == nil {
			goalID = gid
		} else if !errors.Is(gerr, store.ErrNotFound) {
			slog.Warn("worker llm 目标归因失败", "worker", userID, "task", *taskID, "err", gerr)
		}
	}
	if err := st.RecordAIUsage(ctx, store.AIUsage{
		UserID: userID, Kind: "worker_llm", Model: model, Route: "api", Phase: "background",
		InputTokens: in, OutputTokens: outTok, GoalID: goalID, WorkerAttemptID: attemptID,
	}); err != nil {
		slog.Warn("worker llm 用量落库失败", "worker", userID, "err", err)
	}
}

type claudeMessageReq struct {
	Model     string            `json:"model"`
	MaxTokens int               `json:"max_tokens"`
	System    string            `json:"system,omitempty"`
	Messages  []claudeMsgParam  `json:"messages"`
	Tools     []claudeToolParam `json:"tools,omitempty"`
}

type claudeMsgParam struct {
	Role    string          `json:"role"`
	Content []claudeContent `json:"content"`
}

type claudeContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type claudeToolParam struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func openAIWorkerBodyToClaude(body map[string]any, model string, maxTokens int) (*claudeMessageReq, error) {
	msgVals, ok := body["messages"].([]any)
	if !ok || len(msgVals) == 0 {
		return nil, fmt.Errorf("worker llm 请求缺少 messages")
	}
	out := &claudeMessageReq{Model: model, MaxTokens: maxTokens}
	for _, mv := range msgVals {
		m, ok := mv.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("messages 里存在非对象元素")
		}
		role := mapString(m, "role")
		content := mapString(m, "content")
		switch role {
		case "system":
			if content != "" {
				if out.System != "" {
					out.System += "\n\n"
				}
				out.System += content
			}
		case "user":
			out.Messages = append(out.Messages, claudeMsgParam{Role: "user",
				Content: []claudeContent{{Type: "text", Text: content}}})
		case "assistant":
			blocks := make([]claudeContent, 0, 1)
			if content != "" {
				blocks = append(blocks, claudeContent{Type: "text", Text: content})
			}
			if calls, ok := m["tool_calls"].([]any); ok {
				for _, cv := range calls {
					tc, err := openAIToolCallToClaude(cv)
					if err != nil {
						return nil, err
					}
					blocks = append(blocks, tc)
				}
			}
			if len(blocks) == 0 {
				blocks = append(blocks, claudeContent{Type: "text", Text: ""})
			}
			out.Messages = append(out.Messages, claudeMsgParam{Role: "assistant", Content: blocks})
		case "tool":
			id := mapString(m, "tool_call_id")
			if id == "" {
				return nil, fmt.Errorf("tool 消息缺少 tool_call_id")
			}
			out.Messages = append(out.Messages, claudeMsgParam{Role: "user",
				Content: []claudeContent{{Type: "tool_result", ToolUseID: id, Content: content}}})
		default:
			return nil, fmt.Errorf("不支持的 worker llm role: %q", role)
		}
	}
	if tools, ok := body["tools"].([]any); ok {
		for _, tv := range tools {
			t, err := openAIToolToClaude(tv)
			if err != nil {
				return nil, err
			}
			out.Tools = append(out.Tools, t)
		}
	}
	return out, nil
}

func openAIToolCallToClaude(v any) (claudeContent, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return claudeContent{}, fmt.Errorf("tool_calls 里存在非对象元素")
	}
	fn, ok := m["function"].(map[string]any)
	if !ok {
		return claudeContent{}, fmt.Errorf("tool_call 缺少 function")
	}
	args := mapString(fn, "arguments")
	if args == "" {
		args = "{}"
	}
	raw := json.RawMessage(args)
	if !json.Valid(raw) {
		raw = json.RawMessage(`{"_raw":` + strconvQuote(args) + `}`)
	}
	return claudeContent{
		Type:  "tool_use",
		ID:    mapString(m, "id"),
		Name:  mapString(fn, "name"),
		Input: raw,
	}, nil
}

func openAIToolToClaude(v any) (claudeToolParam, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return claudeToolParam{}, fmt.Errorf("tools 里存在非对象元素")
	}
	fn, ok := m["function"].(map[string]any)
	if !ok {
		return claudeToolParam{}, fmt.Errorf("tool 缺少 function")
	}
	params := fn["parameters"]
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return claudeToolParam{}, fmt.Errorf("tool parameters 无法序列化")
	}
	return claudeToolParam{
		Name:        mapString(fn, "name"),
		Description: mapString(fn, "description"),
		InputSchema: raw,
	}, nil
}

func mapString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func claudeWorkerRespToOpenAI(raw []byte) ([]byte, error) {
	var in struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("解析 Anthropic 响应失败: %w", err)
	}
	var textParts []string
	var calls []map[string]any
	for _, b := range in.Content {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				textParts = append(textParts, b.Text)
			}
		case "tool_use":
			args := string(b.Input)
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{
				"id":   b.ID,
				"type": "function",
				"function": map[string]any{
					"name":      b.Name,
					"arguments": args,
				},
			})
		}
	}
	msg := map[string]any{"role": "assistant", "content": strings.Join(textParts, "\n")}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	out := map[string]any{
		"id":    in.ID,
		"model": in.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens":     in.Usage.InputTokens,
			"completion_tokens": in.Usage.OutputTokens,
			"input_tokens":      in.Usage.InputTokens,
			"output_tokens":     in.Usage.OutputTokens,
		},
	}
	return json.Marshal(out)
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (s *Server) runtimeLLMModel(ctx context.Context) string {
	if s.store == nil {
		return strings.TrimSpace(s.llm.Model)
	}
	model, err := s.store.GetKV(ctx, store.KVAIModel)
	if err != nil {
		slog.Warn("读取 worker LLM 运行时模型失败，使用配置默认模型", "key", store.KVAIModel, "err", err)
		return strings.TrimSpace(s.llm.Model)
	}
	if model = strings.TrimSpace(model); model != "" {
		return model
	}
	return strings.TrimSpace(s.llm.Model)
}

// Optional numbers should be queryable in both text and JSON logs. A missing
// exit code is different from a process that exited with code zero.
func optionalNumber[T ~int | ~int64](key string, value *T) slog.Attr {
	if value == nil {
		return slog.Attr{}
	}
	return slog.Int64(key, int64(*value))
}

// handleWorkerNext claims a durable execution and injects server-owned context.
// The response also carries the legacy "task" key during one rolling upgrade;
// its id is the run id, so old workers still report against the correct lease.
func (s *Server) handleWorkerNext(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	startedAt := time.Now()
	ctx := r.Context()
	_ = s.store.WorkerHeartbeat(ctx, u.ID)

	// Every agent engine uses the built-in reviewer, even when its interactive
	// CLI uses local credentials. Don't lease incompatible work to an old binary.
	native := r.URL.Query().Get("responses") == "v1"
	commandsOnly := !native && s.llmProvider() == config.ProviderOpenAI &&
		workerproto.RequiresResponsesTools(s.runtimeLLMModel(ctx))
	claimNext := s.store.ClaimNextWorkerRun
	if commandsOnly {
		claimNext = s.store.ClaimNextWorkerCommand
	}
	run, err := claimNext(ctx, u.ID)
	if errors.Is(err, store.ErrNotFound) {
		if commandsOnly {
			writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": workerUpgradeHint})
			return
		}
		w.WriteHeader(http.StatusNoContent) // 无活可干
		return
	}
	if err != nil {
		slog.Error("worker 认领执行失败", "worker", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "认领失败"})
		return
	}
	delivered := false
	defer func() {
		if delivered {
			return
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rerr := s.store.ReleaseWorkerRunClaim(releaseCtx, run.ID, u.ID, run.ClaimID); rerr != nil && !errors.Is(rerr, store.ErrNotFound) {
			slog.Error("worker 领取执行后交付失败，释放 claim 失败", "worker", u.ID, "run", run.ID, "err", rerr)
		}
	}()
	engine := strings.TrimSpace(r.URL.Query().Get("engine"))
	ws, err := s.store.ClaimWorkerSession(ctx, u.ID, engine, run.ScopeType, run.ScopeKey, run.ScopeTitle, run.ID, run.TaskID)
	if err != nil {
		slog.Error("worker 会话认领失败", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "会话认领失败"})
		return
	}
	var task *store.Task
	if run.TaskID != nil {
		task, err = s.store.TaskByID(ctx, *run.TaskID)
		if err != nil {
			slog.Error("worker 执行关联任务读取失败", "worker", u.ID, "run", run.ID, "task", *run.TaskID, "err", err)
			writeJSON(w, http.StatusConflict, map[string]string{"error": "关联任务已失效"})
			return
		}
	}
	// 进化：注入服务端托管的 worker/project 记忆。每个任务仍干净启动 PTY，
	// 长期经验由中枢检索后下发，避免本地记忆分裂、不可审计。
	var lessons []string
	// Give each field its own budget. Long instructions should not push
	// the goal or acceptance criteria out of the retrieval query.
	field := func(s string, limit int) string {
		return boundedWorkerText(textfmt.RedactSecrets(textfmt.StripReasoning(s)), limit)
	}
	query := strings.TrimSpace(strings.Join([]string{field(run.Title, 260), field(run.Goal, 480),
		field(run.Acceptance, 640), field(run.Description, 980)}, " "))
	if ps, err := s.store.ProfilesBy(ctx, u.ID, u.ID); err == nil {
		for i, p := range ps {
			if i >= workerKnowledgeHits {
				break
			}
			lessons = append(lessons, "我的工作画像："+p.Content)
		}
	}
	if u.OwnerID != nil {
		if ps, err := s.store.ProfilesBy(ctx, u.ID, *u.OwnerID); err == nil {
			for i, p := range ps {
				if i >= workerKnowledgeHits {
					break
				}
				lessons = append(lessons, "监护人对我的工作画像："+p.Content)
			}
		}
	}
	var pinnedRules []*store.Knowledge
	if pinned, err := s.store.PinnedRules(ctx); err == nil {
		pinnedRules = pinned
	} else {
		slog.Warn("worker 常驻规则加载失败", "worker", u.ID, "err", err)
	}
	if err := ctx.Err(); err != nil {
		slog.Warn("worker 基础上下文组装被客户端取消，将释放 claim", "worker", u.ID, "run", run.ID, "err", err)
		return
	}
	enrichmentCtx, cancelEnrichment := context.WithTimeout(ctx, workerContextEnrichmentLimit)
	seenKnowledge := make(map[int64]bool)
	appendKnowledge := func(prefix string, items []*store.Knowledge) {
		for _, k := range items {
			if k == nil || !k.Active || k.Kind != store.KnowledgeKindFact || seenKnowledge[k.ID] || !knowledge.RuleApplies(k.Tags, "worker", u.ID) {
				continue
			}
			seenKnowledge[k.ID] = true
			lessons = append(lessons, prefix+k.Title+"："+boundedWorkerText(k.Content, workerContextLineRunes))
		}
	}
	var personal []*store.Knowledge
	var personalErr error
	if s.deps.Knowledge != nil {
		personal, personalErr = s.deps.Knowledge.SearchByAuthor(enrichmentCtx, u.ID, query, workerKnowledgeHits)
	} else {
		personal, personalErr = s.store.SearchKnowledgeByAuthor(enrichmentCtx, u.ID, query, workerKnowledgeHits)
	}
	if personalErr == nil {
		appendKnowledge("我的历史经验：", personal)
	}
	if scopeTag := strings.TrimSpace(run.ScopeKey); scopeTag != "" {
		var scoped []*store.Knowledge
		var scopedErr error
		if s.deps.Knowledge != nil {
			scoped, scopedErr = s.deps.Knowledge.SearchByTag(enrichmentCtx, scopeTag, query, workerKnowledgeHits)
		} else {
			scoped, scopedErr = s.store.SearchKnowledgeByTag(enrichmentCtx, scopeTag, query, workerKnowledgeHits)
		}
		if scopedErr == nil {
			appendKnowledge("本主题历史经验：", scoped)
		}
	}
	if task != nil {
		projectTag := fmt.Sprintf("project:%d", task.ProjectID)
		var project []*store.Knowledge
		var projectErr error
		if s.deps.Knowledge != nil {
			project, projectErr = s.deps.Knowledge.SearchByTag(enrichmentCtx, projectTag, query, workerKnowledgeHits)
		} else {
			project, projectErr = s.store.SearchKnowledgeByTag(enrichmentCtx, projectTag, query, workerKnowledgeHits)
		}
		if projectErr == nil {
			appendKnowledge("本项目历史经验：", project)
		}
	}
	var ks []*store.Knowledge
	if s.deps.Knowledge != nil {
		ks, _ = s.deps.Knowledge.Search(enrichmentCtx, query, workerKnowledgeHits)
	} else {
		ks, _ = s.store.SearchKnowledge(enrichmentCtx, query, workerKnowledgeHits)
	}
	appendKnowledge("", ks)
	// 规则注入：常驻规则 + 与任务语义相关的动态规则中适用 worker 场景的，
	// 放在全部经验之前（规则优先于经验）。
	rules := append([]*store.Knowledge(nil), pinnedRules...)
	var dynRules []*store.Knowledge
	if s.deps.Knowledge != nil {
		dynRules, _ = s.deps.Knowledge.SearchRules(enrichmentCtx, query, workerKnowledgeHits)
	} else {
		dynRules, _ = s.store.SearchRules(enrichmentCtx, query, workerKnowledgeHits)
	}
	rules = append(rules, dynRules...)
	var ruleLines []string
	seenRules := make(map[int64]bool)
	for _, k := range rules {
		if k != nil && !seenRules[k.ID] && knowledge.RuleApplies(k.Tags, "worker", u.ID) {
			seenRules[k.ID] = true
			ruleLines = append(ruleLines, "公司规则（必须遵守）："+k.Title+"："+boundedWorkerText(k.Content, workerContextLineRunes))
		}
	}
	// Explicit skill runs already include their chosen method.
	var skills []*store.Knowledge
	if run.Executor == workerproto.ExecutorAgent && run.ScopeType != "skill" {
		// Leave room for results excluded by the scope and risk checks below.
		const skillCandidates = 4 * workerKnowledgeHits
		if s.deps.Knowledge != nil {
			skills, _ = s.deps.Knowledge.SearchSkills(enrichmentCtx, query, skillCandidates)
		} else {
			skills, _ = s.store.SearchSkills(enrichmentCtx, query, skillCandidates)
		}
	}
	enrichmentErr := enrichmentCtx.Err()
	cancelEnrichment()
	if errors.Is(enrichmentErr, context.DeadlineExceeded) {
		slog.Warn("worker 可选语义上下文达到预算，使用已取得内容继续交付", "worker", u.ID, "run", run.ID,
			"limit", workerContextEnrichmentLimit)
	}
	lessons, catalog := workerReferenceLines(u, ruleLines, skills, lessons, r.URL.Query().Get("skills") == "v1")
	if err := ctx.Err(); err != nil {
		slog.Warn("worker 领取上下文组装被客户端取消，将释放 claim", "worker", u.ID, "run", run.ID, "err", err)
		return
	}
	newest, review, err := s.store.RecentWorkerHistory(ctx, run, workerHistoryEntries, workerHistoryLineRunes)
	if err != nil {
		slog.Error("worker 进度与验收意见读取失败", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取任务上下文失败"})
		return
	}
	history, feedback := workerHistory(newest, review, r.URL.Query().Get("feedback") == "separate")
	var attachments []workerFileJSON
	seenFiles := map[int64]bool{}
	appendFiles := func(files []store.File, kind, caption string) {
		for _, file := range files {
			if seenFiles[file.ID] {
				continue
			}
			seenFiles[file.ID] = true
			q := url.Values{"run_id": {fmt.Sprint(run.ID)}, "claim_id": {run.ClaimID}}
			attachments = append(attachments, workerFileJSON{
				fileJSON: toFileJSON(file, "/api/worker/files/"+fmt.Sprint(file.ID)+"?"+q.Encode()),
				Kind:     kind, Caption: caption,
			})
		}
	}
	if files, err := s.store.WorkerRunFiles(ctx, run.ID, "input"); err == nil {
		appendFiles(files, "attachment", "执行输入")
	} else {
		slog.Warn("worker 执行输入查询失败", "worker", u.ID, "run", run.ID, "err", err)
	}
	if task != nil {
		if fs, err := s.store.TaskFileAttachments(ctx, task.ID); err == nil {
			appendFiles(fs, "attachment", "任务输入")
		} else {
			slog.Warn("worker 附件查询失败", "worker", u.ID, "run", run.ID, "task", task.ID, "err", err)
		}
		if arts, err := s.store.TaskArtifacts(ctx, task.ID); err == nil {
			for _, artifact := range arts {
				if seenFiles[artifact.File.ID] {
					continue
				}
				seenFiles[artifact.File.ID] = true
				q := url.Values{"run_id": {fmt.Sprint(run.ID)}, "claim_id": {run.ClaimID}}
				attachments = append(attachments, workerFileJSON{
					fileJSON: toFileJSON(artifact.File, "/api/worker/files/"+fmt.Sprint(artifact.File.ID)+"?"+q.Encode()),
					Kind:     "previous_artifact", Caption: artifact.Caption,
				})
			}
		} else {
			slog.Warn("worker 产物查询失败", "worker", u.ID, "run", run.ID, "task", task.ID, "err", err)
		}
	}
	if files, err := s.store.WorkerRunFiles(ctx, run.ID, "artifact"); err == nil {
		appendFiles(files, "previous_artifact", "本执行先前上传的产物")
	} else {
		slog.Warn("worker 执行产物查询失败", "worker", u.ID, "run", run.ID, "err", err)
	}
	command := ""
	commandPTY := false
	if run.Executor == workerproto.ExecutorCommand {
		var input store.WorkerCommandInput
		if err := json.Unmarshal(run.Input, &input); err != nil || strings.TrimSpace(input.Command) == "" {
			slog.Error("worker 命令执行输入损坏", "run", run.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "执行输入损坏"})
			return
		}
		command, commandPTY = input.Command, input.PTY
	}
	if err := ctx.Err(); err != nil {
		slog.Warn("worker 领取响应写回前客户端已取消，将释放 claim", "worker", u.ID, "run", run.ID, "err", err)
		return
	}
	slog.Info("worker 领取执行", "worker", u.ID, "run", run.ID, optionalNumber("task", run.TaskID), "session", ws.ID, "scope", ws.ScopeKey,
		"prepare_dur", time.Since(startedAt).Round(time.Millisecond), "knowledge_hits", len(lessons), "skill_options", len(catalog), "history", len(history), "attachments", len(attachments))
	payload := map[string]any{
		"id": run.ID, "task_id": run.TaskID, "executor": run.Executor,
		"title": run.Title, "goal": run.Goal, "description": run.Description,
		"acceptance": run.Acceptance, "command": command, "command_pty": commandPTY,
		"result_required": run.ResultRequired, "result_schema": run.ResultSchema,
		"claim_id": run.ClaimID, "attachments": attachments,
		"session": workerSessionJSON{
			ID: ws.ID, Engine: ws.Engine, ScopeType: ws.ScopeType, ScopeKey: ws.ScopeKey,
			Title: ws.Title, Workdir: ws.Workdir, EngineSessionRef: ws.EngineSessionRef,
			EngineRuntimeFingerprint: ws.EngineRuntimeFingerprint, Summary: ws.Summary,
		},
	}
	if native && run.Executor == workerproto.ExecutorAgent && s.workerUsesResponses(s.runtimeLLMModel(ctx)) {
		payload["model_wire_api"] = "responses"
	}
	if task != nil {
		payload["kind"] = task.Kind
		if r.URL.Query().Get("practice") == "v1" && run.ProjectAgent(task) {
			practiceCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			item, err := s.store.AssignWorkerPracticeWithMatcher(practiceCtx, run, task, ws.Engine, s.practiceMatcher(u.ID))
			cancel()
			if err != nil {
				slog.Warn("项目经验暂不可用，继续交付任务", "run", run.ID, "err", err)
			} else if item != nil {
				payload["practice"] = item
			}
		}
		if feedback != "" {
			payload["review_feedback"] = feedback
		}
	}
	response := map[string]any{
		"run": payload, "task": payload, "knowledge": lessons, "history": history,
	}
	if len(catalog) > 0 {
		response["skills"] = catalog
	}
	if run.Executor == workerproto.ExecutorAgent && r.URL.Query().Get("research") == "v1" {
		response["research"] = s.workerResearchCatalog(u)
	}
	if err := writeJSON(w, http.StatusOK, response); err != nil {
		slog.Warn("worker 执行响应写回失败，将释放 claim", "worker", u.ID, "run", run.ID, "err", err)
		return
	}
	delivered = true
}

// Older clients read review comments from history. New ones ask for the
// formal decision separately so a long review does not consume the log budget.
func workerHistory(newest []string, review string, separate bool) ([]string, string) {
	feedback := boundedWorkerText(review, store.ReviewFeedbackRunes)
	count := workerHistoryEntries
	legacy := ""
	if !separate && feedback != "" {
		legacy = boundedWorkerText(feedback, workerHistoryLineRunes)
		count--
	}
	lines := boundedWorkerLines(newest[:min(len(newest), count)], workerHistoryLineRunes,
		workerHistoryTotalRunes-utf8.RuneCountInString(legacy))
	slices.Reverse(lines)
	if legacy != "" {
		lines = append(lines, legacy)
	}
	return lines, feedback
}

func boundedWorkerText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func boundedWorkerLines(lines []string, perLine, total int) []string {
	if perLine <= 0 || total <= 0 {
		return nil
	}
	out := make([]string, 0, len(lines))
	remaining := total
	for _, line := range lines {
		if remaining <= 0 {
			break
		}
		line = boundedWorkerText(line, min(perLine, remaining))
		if line == "" {
			continue
		}
		out = append(out, line)
		remaining -= len([]rune(line))
	}
	return out
}

// handleWorkerProgress worker 回传执行进度（CLI 屏幕或命令输出的节流片段）。
func (s *Server) resolveWorkerRunID(ctx context.Context, workerID, runID, legacyTaskID int64, claimID string) (int64, error) {
	if runID <= 0 {
		runID = legacyTaskID
	}
	if runID <= 0 || strings.TrimSpace(claimID) == "" {
		return 0, store.ErrNotFound
	}
	return s.store.ResolveWorkerRunID(ctx, runID, workerID, strings.TrimSpace(claimID))
}

func (s *Server) handleWorkerHeartbeat(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID   int64  `json:"run_id"`
		TaskID  int64  `json:"task_id"`
		ClaimID string `json:"claim_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || strings.TrimSpace(req.ClaimID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id 与 claim_id 必填"})
		return
	}
	runID, err := s.resolveWorkerRunID(r.Context(), u.ID, req.RunID, req.TaskID, req.ClaimID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	if err := s.store.HeartbeatWorkerRun(r.Context(), runID, u.ID, req.ClaimID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "续租失败"})
		return
	}
	// HTTP-only workers stop polling while busy. Record presence after the
	// run transaction commits, avoiding a run -> users lock inversion.
	_ = s.store.WorkerHeartbeat(r.Context(), u.ID)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

func (s *Server) handleWorkerProgress(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID     int64  `json:"run_id"`
		TaskID    int64  `json:"task_id"`
		ClaimID   string `json:"claim_id"`
		RequestID string `json:"request_id"`
		Content   string `json:"content"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || strings.TrimSpace(req.ClaimID) == "" || strings.TrimSpace(req.Content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id、claim_id 与 content 必填"})
		return
	}
	runID, err := s.resolveWorkerRunID(r.Context(), u.ID, req.RunID, req.TaskID, req.ClaimID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	// Worker progress is authorized task state and may be needed verbatim by a
	// resumed Agent. Presentation, audit, and learning surfaces redact separately.
	req.Content = truncateRunes(req.Content, 16000)
	if len(strings.TrimSpace(req.RequestID)) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request_id 过长"})
		return
	}
	inserted, err := s.store.AddWorkerRunProgress(r.Context(), runID, u.ID, req.ClaimID, req.RequestID, req.Content)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不允许记录进度（可能已被改派或重置）"})
			return
		case errors.Is(err, store.ErrConflict):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "request_id 已被另一份进度内容使用"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "记录失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": "1", "recorded": inserted})
}

// handleWorkerSession persists native CLI continuity while the exact task claim
// is still active. This closes the power-loss window before submit/fail/input.
func (s *Server) handleWorkerSession(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID                    int64  `json:"run_id"`
		TaskID                   int64  `json:"task_id"`
		ClaimID                  string `json:"claim_id"`
		WorkerSessionID          int64  `json:"worker_session_id"`
		SessionSummary           string `json:"session_summary"`
		EngineSessionRef         string `json:"engine_session_ref"`
		EngineRuntimeFingerprint string `json:"engine_runtime_fingerprint"`
		Workdir                  string `json:"workdir"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || req.WorkerSessionID == 0 ||
		strings.TrimSpace(req.ClaimID) == "" || strings.TrimSpace(req.EngineSessionRef) == "" || strings.TrimSpace(req.Workdir) == "" ||
		!validEngineRuntimeFingerprint(req.EngineRuntimeFingerprint) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id、claim_id、worker_session_id、engine_session_ref 与 workdir 必填"})
		return
	}
	runID, err := s.resolveWorkerRunID(r.Context(), u.ID, req.RunID, req.TaskID, req.ClaimID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	req.SessionSummary = truncateRunes(req.SessionSummary, 1200)
	if err := s.store.UpdateWorkerSessionForClaim(r.Context(), req.WorkerSessionID, u.ID, runID,
		req.ClaimID, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务 claim 或 worker 会话已失效"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存 worker 会话失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

func (s *Server) persistFinalizedWorkerSession(ctx context.Context, workerSessionID, workerID, runID int64, claimID, finalizationID, summary, engineRef, runtimeFingerprint, workdir string) error {
	if workerSessionID <= 0 {
		return nil
	}
	if err := s.store.UpdateWorkerSessionForFinalization(ctx, workerSessionID, workerID, runID,
		claimID, finalizationID, summary, engineRef, runtimeFingerprint, workdir); err != nil {
		return err
	}
	return nil
}

func validEngineRuntimeFingerprint(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return true // rolling compatibility with workers predating 0067
	}
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (s *Server) handleWorkerRequestInput(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID                    int64  `json:"run_id"`
		TaskID                   int64  `json:"task_id"`
		ClaimID                  string `json:"claim_id"`
		FinalizationID           string `json:"finalization_id"`
		Content                  string `json:"content"`
		WorkerSessionID          int64  `json:"worker_session_id"`
		SessionSummary           string `json:"session_summary"`
		EngineSessionRef         string `json:"engine_session_ref"`
		EngineRuntimeFingerprint string `json:"engine_runtime_fingerprint"`
		Workdir                  string `json:"workdir"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || strings.TrimSpace(req.ClaimID) == "" ||
		strings.TrimSpace(req.Content) == "" || !validEngineRuntimeFingerprint(req.EngineRuntimeFingerprint) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id、claim_id 与 content 必填"})
		return
	}
	req.Content = truncateRunes(req.Content, 4000)
	req.SessionSummary = truncateRunes(req.SessionSummary, 1200)
	finalization := workerFinalization(req.FinalizationID, req.ClaimID, "request_input", struct {
		Content, SessionSummary, EngineSessionRef, EngineRuntimeFingerprint, Workdir string
		WorkerSessionID                                                              int64
	}{req.Content, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir, req.WorkerSessionID})
	ctx := r.Context()
	candidate := req.RunID
	if candidate == 0 {
		candidate = req.TaskID
	}
	runID, err := s.store.ResolveWorkerRunIDForFinalization(ctx, candidate, u.ID, req.ClaimID, finalization.ID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	run, task, replayed, err := s.store.RequestWorkerRunInput(ctx, runID, u.ID, req.ClaimID, req.Content, finalization)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不允许请求补充信息（可能已被改派或重置）"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂停任务失败"})
		return
	}
	if err := s.persistFinalizedWorkerSession(ctx, req.WorkerSessionID, u.ID, runID,
		req.ClaimID, finalization.ID, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir); err != nil {
		slog.Warn("补充信息会话状态保存失败，将等待同一提交重试", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "worker 会话暂未完成保存，请重试同一提交"})
		return
	}
	if s.bus != nil {
		eventKey := fmt.Sprintf("worker-run:%d:finalization:%s:input", runID, finalization.ID)
		enqueued := true
		if task != nil && task.AssignerID != u.ID {
			enqueued = s.bus.EnqueueRequiredOnce(eventKey, "任务需要补充信息", task.AssignerID,
				fmt.Sprintf("AI 员工「%s」执行任务「%s」（任务内部编号 %d）时需要你补充信息：%s",
					u.Name, task.Title, task.ID, truncateRunes(req.Content, 500)))
		} else if task == nil && run.RequestedBy != u.ID {
			enqueued = s.bus.EnqueueRequiredOnce(eventKey, "Worker 执行需要补充信息", run.RequestedBy,
				fmt.Sprintf("AI 员工「%s」执行「%s」（执行内部编号 %d）时需要你补充信息：%s",
					u.Name, run.Title, run.ID, truncateRunes(req.Content, 500)))
		}
		if !enqueued {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "补充信息通知暂未完成入队，请重试同一提交"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": "1", "replayed": replayed, "session_saved": true})
}

// handleWorkerFail records an execution failure, releases the exact claim and
// applies durable retry/backoff. Repeated failures pause for the assigner rather
// than submitting an interrupted run as completed work.
func (s *Server) handleWorkerFail(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID                    int64  `json:"run_id"`
		TaskID                   int64  `json:"task_id"`
		ClaimID                  string `json:"claim_id"`
		FinalizationID           string `json:"finalization_id"`
		Error                    string `json:"error"`
		WorkerSessionID          int64  `json:"worker_session_id"`
		SessionSummary           string `json:"session_summary"`
		EngineSessionRef         string `json:"engine_session_ref"`
		EngineRuntimeFingerprint string `json:"engine_runtime_fingerprint"`
		Workdir                  string `json:"workdir"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || strings.TrimSpace(req.ClaimID) == "" ||
		strings.TrimSpace(req.Error) == "" || !validEngineRuntimeFingerprint(req.EngineRuntimeFingerprint) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id、claim_id 与 error 必填"})
		return
	}
	req.Error = truncateRunes(req.Error, 4000)
	req.SessionSummary = truncateRunes(req.SessionSummary, 1200)
	finalization := workerFinalization(req.FinalizationID, req.ClaimID, "fail", struct {
		Error, SessionSummary, EngineSessionRef, EngineRuntimeFingerprint, Workdir string
		WorkerSessionID                                                            int64
	}{req.Error, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir, req.WorkerSessionID})
	ctx := r.Context()
	candidate := req.RunID
	if candidate == 0 {
		candidate = req.TaskID
	}
	runID, err := s.store.ResolveWorkerRunIDForFinalization(ctx, candidate, u.ID, req.ClaimID, finalization.ID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	run, task, replayed, err := s.store.FailWorkerRun(ctx, runID, u.ID, req.ClaimID, req.Error, finalization)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前 claim 已失效"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "记录 worker 失败状态失败"})
		return
	}
	if err := s.persistFinalizedWorkerSession(ctx, req.WorkerSessionID, u.ID, runID,
		req.ClaimID, finalization.ID, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir); err != nil {
		slog.Warn("失败执行的会话状态保存失败，将等待同一提交重试", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "worker 会话暂未完成保存，请重试同一提交"})
		return
	}
	if run.Status == store.WorkerRunAwaitingInput && s.bus != nil {
		eventKey := fmt.Sprintf("worker-run:%d:finalization:%s:paused", runID, finalization.ID)
		enqueued := true
		if task != nil && task.AssignerID != u.ID {
			enqueued = s.bus.EnqueueRequiredOnce(eventKey, "Worker 任务连续失败", task.AssignerID,
				fmt.Sprintf("AI 员工「%s」执行任务「%s」（任务内部编号 %d）连续失败，执行已暂停等待处理。最近错误：%s",
					u.Name, task.Title, task.ID, truncateRunes(run.LastError, 500)))
		} else if task == nil && run.RequestedBy != u.ID {
			enqueued = s.bus.EnqueueRequiredOnce(eventKey, "Worker 执行连续失败", run.RequestedBy,
				fmt.Sprintf("AI 员工「%s」执行「%s」（执行内部编号 %d）连续失败，已暂停等待处理。最近错误：%s",
					u.Name, run.Title, run.ID, truncateRunes(run.LastError, 500)))
		}
		if !enqueued {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "失败通知暂未完成入队，请重试同一提交"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": "1", "status": run.Status, "retry_at": run.AvailableAt, "attempts": run.Attempts, "replayed": replayed, "session_saved": true,
	})
}

// handleWorkerSubmit finalizes the exact execution lease. Linked work then
// advances its business task; direct runs finish without creating review noise.
func (s *Server) handleWorkerSubmit(w http.ResponseWriter, r *http.Request) {
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var req struct {
		RunID                    int64           `json:"run_id"`
		TaskID                   int64           `json:"task_id"`
		ClaimID                  string          `json:"claim_id"`
		FinalizationID           string          `json:"finalization_id"`
		Summary                  string          `json:"summary"`
		Lessons                  string          `json:"lessons"`
		PracticeUsed             *bool           `json:"practice_used"`
		WorkerSessionID          int64           `json:"worker_session_id"`
		SessionSummary           string          `json:"session_summary"`
		EngineSessionRef         string          `json:"engine_session_ref"`
		EngineRuntimeFingerprint string          `json:"engine_runtime_fingerprint"`
		Workdir                  string          `json:"workdir"`
		Outcome                  string          `json:"outcome"`
		ExitCode                 *int            `json:"exit_code"`
		StructuredResult         json.RawMessage `json:"structured_result"`
		// Deprecated rolling-upgrade input from workers older than 0063.
		LegacyCommandExitCode *int `json:"command_exit_code"`
	}
	if err := decodeJSON(w, r, &req); err != nil || (req.RunID == 0 && req.TaskID == 0) || strings.TrimSpace(req.ClaimID) == "" ||
		strings.TrimSpace(req.Summary) == "" || !validEngineRuntimeFingerprint(req.EngineRuntimeFingerprint) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "run_id、claim_id 与 summary 必填"})
		return
	}
	// The run and native-session records are private canonical state. Keeping
	// them lossless lets a later PTY resume inspect exact output and credentials.
	req.Summary = truncateRunes(req.Summary, 64000)
	req.Lessons = truncateRunes(req.Lessons, 20000)
	req.SessionSummary = truncateRunes(req.SessionSummary, 1200)
	structuredResult, resultErr := workerproto.NormalizeStructuredResult(req.StructuredResult)
	if resultErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": resultErr.Error()})
		return
	}
	req.StructuredResult = structuredResult
	// Older workers did not send outcome. Their submit endpoint still meant that
	// execution finished; an optional legacy exit code refines success/failure.
	outcome, exitCode, validOutcome := resolveWorkerSubmissionOutcome(req.Outcome, req.ExitCode, req.LegacyCommandExitCode)
	if !validOutcome {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "outcome 必须为 succeeded 或 failed"})
		return
	}
	req.ExitCode = exitCode
	finalization := workerFinalization(req.FinalizationID, req.ClaimID, "complete", struct {
		Summary, Lessons, SessionSummary, EngineSessionRef, EngineRuntimeFingerprint, Workdir, Outcome string
		ExitCode                                                                                       *int
		WorkerSessionID                                                                                int64
		StructuredResult                                                                               json.RawMessage
		PracticeUsed                                                                                   *bool `json:"practice_used,omitempty"`
	}{req.Summary, req.Lessons, req.SessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir, string(outcome), req.ExitCode, req.WorkerSessionID, req.StructuredResult, req.PracticeUsed})
	finalization.PracticeUsed = req.PracticeUsed
	ctx := r.Context()
	candidate := req.RunID
	if candidate == 0 {
		candidate = req.TaskID
	}
	runID, err := s.store.ResolveWorkerRunIDForFinalization(ctx, candidate, u.ID, req.ClaimID, finalization.ID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行 claim 已失效"})
		return
	}
	contractRun, err := s.store.WorkerRunByID(ctx, runID)
	if err != nil || contractRun.WorkerID != u.ID {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "执行结果契约不可用"})
		return
	}
	req.StructuredResult, err = workerproto.ValidateStructuredResult(
		contractRun.ResultRequired && outcome == workerproto.OutcomeSucceeded,
		contractRun.ResultSchema, req.StructuredResult)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var learningPayload *workerLearningPayload
	if outcome == workerproto.OutcomeSucceeded {
		switch contractRun.ResultHandler {
		case "":
		case tools.MaterialLearningResultHandler:
			payload, parseErr := parseWorkerLearningPayload(req.StructuredResult)
			if parseErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": parseErr.Error()})
				return
			}
			if err := s.validateWorkerLearningPayload(ctx, contractRun, payload); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			learningPayload = &payload
		default:
			writeJSON(w, http.StatusConflict, map[string]string{"error": "服务端不支持该结构化结果处理器"})
			return
		}
	}
	sessionSummary := strings.TrimSpace(req.SessionSummary)
	// Older clients append their unreviewed lessons to the session summary.
	// Project runs keep these in the original submission until human review.
	if sessionSummary == "" || (contractRun.PracticeSource() && req.Lessons != "") {
		sessionSummary = truncateRunes(req.Summary, 1200)
	}
	// Finalization is atomic against requirement updates/reassignment: those
	// operations cancel this run first, so a stale claim cannot advance the task.
	run, task, chain, replayed, err := s.store.CompleteWorkerRunWithStructuredResult(ctx, runID, u.ID, req.ClaimID,
		req.Summary, req.Lessons, req.StructuredResult, outcome, req.ExitCode, finalization)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "任务当前状态不允许提交（可能已被改派或重置）"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "提交失败"})
		return
	}
	if err := s.persistFinalizedWorkerSession(ctx, req.WorkerSessionID, u.ID, runID,
		req.ClaimID, finalization.ID, sessionSummary, req.EngineSessionRef, req.EngineRuntimeFingerprint, req.Workdir); err != nil {
		slog.Warn("worker 会话最终状态保存失败，将等待同一提交重试", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "worker 会话暂未完成保存，请重试同一提交"})
		return
	}
	if err := s.ingestWorkerLessonCandidate(ctx, u, run, task, req.Lessons); err != nil {
		slog.Warn("worker 经验候选入库失败，将等待同一提交重试", "worker", u.ID, "run", run.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "worker 经验暂未完成入库，请重试同一提交"})
		return
	}
	learned := 0
	if task != nil && learningPayload != nil {
		learned, err = s.ingestWorkerLearningCandidates(ctx, u, run, task, *learningPayload)
		if err != nil {
			slog.Warn("worker 结构化结果入库失败，将等待同一提交重试", "worker", u.ID, "run", run.ID, "task", task.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "结构化结果暂未完成入库，请重试同一提交"})
			return
		}
	}
	// Derived durable state is now complete. Only then wake dependent work and
	// publish completion events; every operation below is idempotent on replay.
	// Replaying a receipt can return today's task. Never publish effects
	// for a later revision using the old finalization key.
	target := run.SubmittedTask()
	sameSubmission := task != nil && target.TaskID == task.ID && target.Revision == task.Revision
	if sameSubmission && task.Status == store.TaskAccepted {
		if err := tools.FireReadyDependents(ctx, s.deps, task.ID); err != nil {
			slog.Warn("worker 完成后的依赖事件入队失败，将等待同一提交重试", "run", run.ID, "task", task.ID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "依赖任务事件暂未完成入队，请重试同一提交"})
			return
		}
		for _, c := range chain {
			if err := tools.FireReadyDependents(ctx, s.deps, c.ID); err != nil {
				slog.Warn("worker 完成后的级联依赖事件入队失败，将等待同一提交重试", "run", run.ID, "task", c.ID, "err", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "级联依赖任务事件暂未完成入队，请重试同一提交"})
				return
			}
		}
	}
	completionKey := store.WorkerCompletionEventKey(runID, finalization.ID)
	if s.bus != nil && sameSubmission {
		events := tools.Deps{Store: s.store, Events: s.bus}
		if !tools.EnqueueChainReviews(ctx, events, u, chain) {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "上级任务验收通知暂未完成入队，请重试同一提交"})
			return
		}
		extra := ""
		if learned > 0 {
			extra = fmt.Sprintf(" 已抽取 %d 条学习候选，可用 list_learning_candidates 审核。", learned)
		}
		if task.Status == store.TaskDone {
			if !tools.EnqueueReview(ctx, events, task, u.ID, completionKey,
				fmt.Sprintf("AI 员工「%s」提交了任务「%s」（任务内部编号 %d）待你验收。提交摘要：%s%s",
					u.Name, task.Title, task.ID, truncateRunes(req.Summary, 400), extra),
				fmt.Sprintf("AI 员工「%s」提交了任务「%s」（任务内部编号 %d），你是指定验收人。", u.Name, task.Title, task.ID)) {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "验收通知暂未完成入队，请重试同一提交"})
				return
			}
		} else if task.AssignerID != u.ID {
			if !s.bus.EnqueueRequiredOnce(completionKey, "任务执行结束", task.AssignerID,
				fmt.Sprintf("AI 员工「%s」已完成任务「%s」（任务内部编号 %d），任务已归入历史。执行摘要：%s%s",
					u.Name, task.Title, task.ID, truncateRunes(req.Summary, 400), extra)) {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "完成通知暂未完成入队，请重试同一提交"})
				return
			}
		}
	} else if s.bus != nil && task == nil && run.RequestedBy != u.ID {
		if !s.bus.EnqueueRequiredOnce(completionKey,
			"Worker 执行结束", run.RequestedBy, workerRunFinishedEventDetail(u.Name, run)) {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "完成通知暂未完成入队，请重试同一提交"})
			return
		}
	}
	taskStatus := ""
	if task != nil {
		taskStatus = task.Status
	}
	slog.Info("worker 完成执行", "worker", u.ID, "run", run.ID, optionalNumber("task", run.TaskID), "outcome", outcome, "run_status", run.Status, "task_status", taskStatus, optionalNumber("exit_code", req.ExitCode), "lessons", req.Lessons != "", "replayed", replayed)
	writeJSON(w, http.StatusOK, map[string]any{"ok": "1", "outcome": outcome, "run_status": run.Status, "task_status": taskStatus, "replayed": replayed, "session_saved": true})
}

func (s *Server) ingestWorkerLessonCandidate(ctx context.Context, u *store.User, run *store.WorkerRun, task *store.Task, value string) error {
	if s == nil || s.store == nil || u == nil || run == nil || run.Executor != workerproto.ExecutorAgent {
		return nil
	}
	if run.PracticeSource() {
		// The accepted attempt is the only source for project practices.
		return nil
	}
	lessons := strings.TrimSpace(textfmt.RedactSecrets(value))
	if lessons == "" {
		return nil
	}
	tags := []string{"worker经验", fmt.Sprintf("worker:%d", u.ID)}
	if task != nil {
		tags = append(tags, fmt.Sprintf("project:%d", task.ProjectID))
	}
	if scope := strings.TrimSpace(run.ScopeKey); scope != "" {
		tags = append(tags, scope)
	}
	createdBy := u.ID
	evidence, _ := json.Marshal(map[string]any{"worker_run_id": run.ID, "task_id": run.TaskID})
	_, err := s.store.CreateLearningCandidate(ctx, store.LearningCandidateInput{
		Kind: store.LearningKindKnowledge, Scope: "global", Title: run.Title, Content: lessons,
		Tags: tags, Evidence: evidence, Confidence: 0.72, MemoryClass: store.LearningMemoryDurable,
		SourceType: "worker_lesson", SourceRef: strconv.FormatInt(run.ID, 10), CreatedBy: &createdBy,
	})
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	return err
}

func workerRunFinishedEventDetail(workerName string, run *store.WorkerRun) string {
	if run == nil {
		return "Worker 执行记录已结束，但结果记录不可用。"
	}
	goal := strings.TrimSpace(run.Goal)
	if goal == "" {
		goal = strings.TrimSpace(run.Title)
	}
	var b strings.Builder
	outcome := strings.TrimSpace(run.Outcome)
	if outcome == "" {
		outcome = "unknown"
	}
	fmt.Fprintf(&b, "AI 员工「%s」的执行请求「%s」（执行内部编号 %d）已结束。", workerName, run.Title, run.ID)
	fmt.Fprintf(&b, "执行器：%s；执行生命周期：%s；执行层结果：%s；证据层级：%s。",
		run.Executor, run.Status, outcome, run.Executor.EvidenceScope())
	if run.ExitCode != nil {
		fmt.Fprintf(&b, "进程退出码：%d。", *run.ExitCode)
	}
	switch run.Executor.EvidenceScope() {
	case workerproto.EvidenceProcessExecution:
		b.WriteString("证据边界：这些字段只证明命令进程的执行状态；必须从输出或产物中找到满足请求目标的内容，才能说业务目标已经达成。")
	case workerproto.EvidenceAgentSubmission:
		b.WriteString("证据边界：这些字段只证明 Agent 已提交执行报告；是否满足业务目标仍以报告内容和业务任务验收状态为准。")
	}
	if goal != "" {
		b.WriteString("请求目标：" + truncateRunes(goal, 300) + "。")
	}
	if summary := strings.TrimSpace(run.Summary); summary != "" {
		b.WriteString("原始执行摘要：" + truncateRunes(summary, 1200))
	}
	return b.String()
}

func resolveWorkerSubmissionOutcome(value string, exitCode, legacyExitCode *int) (workerproto.Outcome, *int, bool) {
	if exitCode == nil {
		exitCode = legacyExitCode
	}
	value = strings.TrimSpace(value)
	if value == "" {
		value = string(workerproto.OutcomeSucceeded)
		if exitCode != nil && *exitCode != 0 {
			value = string(workerproto.OutcomeFailed)
		}
	}
	outcome, ok := workerproto.ParseOutcome(value)
	return outcome, exitCode, ok
}

func workerReferenceLines(u *store.User, rules []string, skills []*store.Knowledge, notes []string, onDemand bool) ([]string, []workerproto.SkillReference) {
	lines := boundedWorkerLines(rules, workerContextLineRunes, workerContextTotalRunes)
	var catalog []workerproto.SkillReference
	seen := make(map[int64]bool)
	left := workerContextTotalRunes
	for _, line := range lines {
		left -= utf8.RuneCountInString(line)
	}
	for _, k := range skills {
		if len(seen) == workerKnowledgeHits {
			break
		}
		if k == nil || k.ID <= 0 || seen[k.ID] || !tools.AutomaticWorkerSkill(k, u) {
			continue
		}
		method, err := store.DecodeSkillContent(k.Content)
		if err != nil {
			slog.Warn("worker 上下文跳过无效 skill", "skill", k.ID, "err", err)
			continue
		}
		// Never cut the method short. Its constraints come last.
		text := store.RenderSkillContent(method)
		line := fmt.Sprintf("参考技能 #%d · %s\n%s", k.ID, k.Title, text)
		n := utf8.RuneCountInString(line)
		if n > min(2*workerContextLineRunes, left) {
			continue
		}
		seen[k.ID] = true
		left -= n
		if onDemand {
			catalog = append(catalog, workerproto.SkillReference{
				ID: k.ID, Title: boundedWorkerText(k.Title, 96), Trigger: boundedWorkerText(method.Trigger, 160),
				Summary: boundedWorkerText(method.Summary, 200), Text: text,
			})
		} else {
			lines = append(lines, line)
		}
	}
	return append(lines, boundedWorkerLines(notes, workerContextLineRunes, left)...), catalog
}

type workerLearningPayload struct {
	Knowledge []struct {
		Title      string          `json:"title"`
		Content    string          `json:"content"`
		Tags       []string        `json:"tags"`
		Confidence float32         `json:"confidence"`
		Evidence   json.RawMessage `json:"evidence"`
	} `json:"knowledge"`
	Entities []struct {
		EntityType string          `json:"entity_type"`
		Name       string          `json:"name"`
		Content    string          `json:"content"`
		FileID     int64           `json:"file_id"`
		Confidence float32         `json:"confidence"`
		Evidence   json.RawMessage `json:"evidence"`
	} `json:"entities"`
	Rules []struct {
		Title      string          `json:"title"`
		Content    string          `json:"content"`
		Scope      string          `json:"scope"`
		Tags       []string        `json:"tags"`
		Confidence float32         `json:"confidence"`
		Evidence   json.RawMessage `json:"evidence"`
	} `json:"rules"`
	Skills []struct {
		Title       string          `json:"title"`
		Trigger     string          `json:"trigger"`
		Summary     string          `json:"summary"`
		Procedure   string          `json:"procedure"`
		Constraints string          `json:"constraints"`
		Scope       string          `json:"scope"`
		Tags        []string        `json:"tags"`
		Confidence  float32         `json:"confidence"`
		Evidence    json.RawMessage `json:"evidence"`
	} `json:"skills"`
	Questions []struct {
		Title    string          `json:"title"`
		Content  string          `json:"content"`
		Evidence json.RawMessage `json:"evidence"`
	} `json:"questions"`
}

func parseWorkerLearningPayload(raw json.RawMessage) (workerLearningPayload, error) {
	var payload workerLearningPayload
	if len(raw) == 0 {
		return payload, workerproto.ErrStructuredResultRequired
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return payload, fmt.Errorf("结构化学习结果解析失败: %w", err)
	}
	return payload, nil
}

func (s *Server) validateWorkerLearningPayload(ctx context.Context, run *store.WorkerRun, payload workerLearningPayload) error {
	if run == nil {
		return errors.New("worker run 不存在")
	}
	files, err := s.store.WorkerRunFiles(ctx, run.ID, "input")
	if err != nil {
		return err
	}
	allowedFiles := make(map[int64]bool, len(files))
	for _, file := range files {
		allowedFiles[file.ID] = true
	}
	for _, entity := range payload.Entities {
		if entity.FileID > 0 && !allowedFiles[entity.FileID] {
			return fmt.Errorf("结构化结果引用了未授权的输入文件 %d", entity.FileID)
		}
	}
	return nil
}

func (s *Server) ingestWorkerLearningCandidates(ctx context.Context, u *store.User, run *store.WorkerRun, t *store.Task, payload workerLearningPayload) (int, error) {
	createdBy := u.ID
	sourceRef := fmt.Sprint(run.ID)
	count := 0
	save := func(in store.LearningCandidateInput) error {
		in.SourceType = "worker_task"
		in.SourceRef = sourceRef
		in.CreatedBy = &createdBy
		in.Tags = append(in.Tags, fmt.Sprintf("worker:%d", u.ID), fmt.Sprintf("project:%d", t.ProjectID))
		_, err := s.store.CreateLearningCandidate(ctx, in)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				count++
				return nil
			}
			return err
		}
		count++
		return nil
	}
	for _, k := range payload.Knowledge {
		if err := save(store.LearningCandidateInput{
			Kind: store.LearningKindKnowledge, Scope: "global", Title: redactLearningText(k.Title), Content: redactLearningText(k.Content),
			Tags: redactLearningTags(k.Tags), Evidence: redactLearningEvidence(k.Evidence), Confidence: k.Confidence, MemoryClass: store.LearningMemoryDurable,
		}); err != nil {
			return count, err
		}
	}
	for index, e := range payload.Entities {
		var fileID *int64
		if e.FileID > 0 {
			id := e.FileID
			fileID = &id
		}
		if _, _, err := s.store.UpsertMaterialEntity(ctx, store.MaterialEntity{
			FileID: fileID, EntityType: strings.TrimSpace(e.EntityType), Name: redactLearningText(e.Name),
			Content: redactLearningText(e.Content), Evidence: redactLearningEvidence(e.Evidence), Confidence: e.Confidence,
			SourceType: "worker_result", SourceRef: sourceRef, SourceItemKey: fmt.Sprintf("entity:%d", index), CreatedBy: &createdBy,
		}); err != nil {
			return count, err
		}
		count++
	}
	for _, r := range payload.Rules {
		scope := strings.TrimSpace(r.Scope)
		if scope == "" {
			scope = "global"
		}
		if err := save(store.LearningCandidateInput{
			Kind: store.LearningKindRule, Scope: scope, Title: redactLearningText(r.Title), Content: redactLearningText(r.Content),
			Tags: redactLearningTags(r.Tags), Evidence: redactLearningEvidence(r.Evidence), Confidence: r.Confidence, MemoryClass: store.LearningMemoryDurable,
		}); err != nil {
			return count, err
		}
	}
	for _, sk := range payload.Skills {
		scope := strings.TrimSpace(sk.Scope)
		if scope == "" {
			scope = "global"
		}
		content, err := buildWorkerSkillContent(
			redactLearningText(sk.Trigger), redactLearningText(sk.Summary),
			redactLearningText(sk.Procedure), redactLearningText(sk.Constraints),
		)
		if err != nil {
			return count, err
		}
		if err := save(store.LearningCandidateInput{
			Kind: store.LearningKindSkill, Scope: scope, Title: redactLearningText(sk.Title),
			Content: content,
			Tags:    redactLearningTags(sk.Tags), Evidence: redactLearningEvidence(sk.Evidence), Confidence: sk.Confidence, MemoryClass: store.LearningMemoryDurable,
		}); err != nil {
			return count, err
		}
	}
	for _, q := range payload.Questions {
		if err := save(store.LearningCandidateInput{
			Kind: store.LearningKindSummary, Scope: "global", Title: "待裁决：" + redactLearningText(q.Title), Content: redactLearningText(q.Content),
			Tags: []string{"待裁决"}, Evidence: redactLearningEvidence(q.Evidence), MemoryClass: store.LearningMemoryTransient,
		}); err != nil {
			return count, err
		}
	}
	if count > 0 {
		slog.Info("worker 学习候选已入库", "worker", u.ID, "task", t.ID, "count", count)
	}
	return count, nil
}

func redactLearningText(value string) string {
	return strings.TrimSpace(textfmt.RedactSecrets(value))
}

func redactLearningTags(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = redactLearningText(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func redactLearningEvidence(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	redacted := json.RawMessage(textfmt.RedactSecrets(string(raw)))
	if !json.Valid(redacted) {
		return json.RawMessage(`{}`)
	}
	return redacted
}

func buildWorkerSkillContent(trigger, summary, procedure, constraints string) (string, error) {
	return store.EncodeSkillContent(store.NewSkillContent(trigger, summary, procedure, constraints))
}

// Keep the same identity boundary for the form endpoint and the MCP catalog.
func needsDirectUser(t ai.Tool) bool { return t.DirectUserOnly || t.Domain == tools.CapabilityFinance }

// mcpServer 对外 MCP：按 token 换用户，暴露其权限内的工具集。
func (s *Server) mcpServer(r *http.Request) *mcp.Server {
	u := s.authenticate(r)
	if u == nil {
		return nil
	}
	ts := tools.ForUserContext(r.Context(), s.deps, u, nil)
	if strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" {
		ts = slices.DeleteFunc(ts, needsDirectUser)
	}
	return mcpbridge.NewServer("nbco", "1", tools.StripApprovalRequired(ts))
}

// Serve 启动 HTTP/HTTPS 服务并随 ctx 关停。certFile/keyFile 为空时走明文 HTTP。
func (s *Server) Serve(ctx context.Context, addr, certFile, keyFile string) error {
	s.stopInboxWatch = ctx.Done()
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 不设 ReadTimeout：它覆盖「读完整个请求体」，与 200MB 上传/产物回传
		// （可长达分钟级）直接冲突；慢速头攻击由 ReadHeaderTimeout 挡。
		// 同样不设全局 WriteTimeout：Go 从读完请求头就开始计时，30 分钟文件
		// 传输或长 AI 轮次会在真正写响应前耗尽它。各长操作由自身 context 限时。
		IdleTimeout: 2 * time.Minute,
	}
	errCh := make(chan error, 1)
	go func() {
		if certFile != "" && keyFile != "" {
			errCh <- srv.ListenAndServeTLS(certFile, keyFile)
			return
		}
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
