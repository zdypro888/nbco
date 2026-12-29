// Package embed 封装 OpenAI 兼容的 embeddings 客户端，用 eino 的 openai embedding
// 组件实现（与中枢 chat 引擎同一套 eino/acl，风格统一、复用其批处理与错误处理）。
// nbco 用它把知识、worker 经验向量化做语义检索；未配 embed_model 时中枢不构建它，
// 检索回退词法。对外仍是 ai.Embedder（返回 []float32），knowledge/存储层不感知 eino。
package embed

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	einoembed "github.com/cloudwego/eino-ext/components/embedding/openai"
	openai "github.com/meguminnnnnnnnn/go-openai"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
)

const (
	defaultEmbedHTTPTimeout = 5 * time.Minute
	embedMaxAttempts        = 3
	embedRetryBaseDelay     = 250 * time.Millisecond
)

// Client 实现 ai.Embedder，内部委托 eino 的 openai embedding 组件。
type Client struct {
	model    string
	identity string
	emb      *einoembed.Embedder
}

// New 按配置建 embedder。主引擎为 OpenAI 兼容时，embed_base_url / embed_api_key
// 为空可回退主引擎配置；主引擎为 Claude/Anthropic 兼容时必须显式配置
// embed_base_url，避免把 /embeddings 打到 Anthropic 兼容接口。
// 返回接口以保证未配置时传给 knowledge 和 semantic 的是真正的 nil。
// 返回 (*Client)(nil) 再转为接口会让词法检索误走向量路径。
func New(cfg config.AIConfig) (ai.Embedder, error) {
	model := strings.TrimSpace(cfg.EmbedModel)
	if model == "" {
		return nil, nil
	}
	base := strings.TrimSpace(cfg.EmbedBaseURL)
	if base == "" && cfg.Provider == config.ProviderOpenAI {
		base = cfg.BaseURL
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, fmt.Errorf("embed_model 已设但无 OpenAI 兼容 base_url：请配 ai.embed_base_url")
	}
	key := strings.TrimSpace(cfg.EmbedAPIKey)
	if key == "" && cfg.Provider == config.ProviderOpenAI {
		key = cfg.APIKey
	}
	timeout := defaultEmbedHTTPTimeout
	if cfg.TimeoutMS > 0 {
		timeout = time.Duration(cfg.TimeoutMS) * time.Millisecond
	}
	emb, err := einoembed.NewEmbedder(context.Background(), &einoembed.EmbeddingConfig{
		APIKey:  key,
		BaseURL: base, // 非 Azure：acl 拼 {base}/embeddings（base 含 /v1 与 chat 一致）
		Model:   model,
		Timeout: timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("构建 embedder: %w", err)
	}
	identity := model
	if revision := strings.TrimSpace(cfg.EmbedRevision); revision != "" {
		identity += "@" + revision
	}
	return &Client{model: model, identity: identity, emb: emb}, nil
}

// Model returns the semantic-index identity. API requests still use model;
// revision only separates collections when runtime policy changes.
func (c *Client) Model() string { return c.identity }

// Embed 批量向量化，返回与 texts 一一对应的向量（float64→float32，存 real[] 更省）。
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var (
		vecs [][]float64
		err  error
	)
	for attempt := range embedMaxAttempts {
		vecs, err = c.emb.EmbedStrings(ctx, texts)
		if err == nil || !retryableEmbeddingError(ctx, err) || attempt == embedMaxAttempts-1 {
			break
		}
		delay := embedRetryBaseDelay * time.Duration(1<<attempt)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(texts) {
		return nil, fmt.Errorf("embeddings 返回 %d 条，期望 %d", len(vecs), len(texts))
	}
	out := make([][]float32, len(vecs))
	dimension := len(vecs[0])
	for i, v := range vecs {
		if len(v) == 0 {
			return nil, fmt.Errorf("embeddings 第 %d 条为空", i)
		}
		if len(v) != dimension {
			return nil, fmt.Errorf("embeddings 第 %d 条维度为 %d，期望 %d", i, len(v), dimension)
		}
		f32 := make([]float32, len(v))
		for j, x := range v {
			if math.IsNaN(x) || math.IsInf(x, 0) || x > math.MaxFloat32 || x < -math.MaxFloat32 {
				return nil, fmt.Errorf("embeddings 第 %d 条第 %d 维不是有效 float32", i, j)
			}
			f32[j] = float32(x)
		}
		out[i] = f32
	}
	return out, nil
}

func retryableEmbeddingError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		return retryableHTTPStatus(apiErr.HTTPStatusCode)
	}
	var requestErr *openai.RequestError
	if errors.As(err, &requestErr) {
		return retryableHTTPStatus(requestErr.HTTPStatusCode) || requestErr.HTTPStatusCode == 0
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func retryableHTTPStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusConflict ||
		status == http.StatusTooEarly || status == http.StatusTooManyRequests ||
		status >= http.StatusInternalServerError
}
