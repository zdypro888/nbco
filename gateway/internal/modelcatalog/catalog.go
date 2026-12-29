// Package modelcatalog discovers selectable models for the two admin gateways.
// Only an explicit list or switch operation should contact the provider.
package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zdypro888/nbco/config"
)

const (
	Runtime = "runtime"
	Catalog = "catalog"
)

type List struct {
	Source string
	Models []string
}

type Client struct {
	Provider, BaseURL, APIKey string
}

func ValidName(s string) bool {
	if s == "" || len(s) > 160 || s != strings.TrimSpace(s) || len(strings.Fields(s)) != 1 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == '<' || r == '>' || r == '&'
	})
}

// Discover uses Claude's native API directly. For custom OpenAI-compatible
// gateways, a declared runtime list (even an empty one) takes precedence.
func (c Client) Discover(ctx context.Context) (List, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	switch c.Provider {
	case config.ProviderOpenAI, config.ProviderClaude:
	case "":
		// Older embedders supplied only an OpenAI-compatible base URL.
		if base == "" {
			return List{}, errors.New("未配置模型服务")
		}
	default:
		return List{}, errors.New("不支持的模型服务")
	}
	if c.Provider == config.ProviderClaude {
		if base == "" {
			base = "https://api.anthropic.com"
		}
		base = strings.TrimSuffix(base, "/v1") + "/v1"
	} else if base != "" {
		list, err := c.runtime(ctx, strings.TrimSuffix(base, "/v1")+"/ollama/api/ps")
		if !errors.Is(err, errUnsupported) {
			return list, err
		}
	} else {
		base = "https://api.openai.com/v1"
	}
	return c.catalog(ctx, base+"/models")
}

var errUnsupported = errors.New("上游不提供运行时模型列表")

func (c Client) fetch(ctx context.Context, endpoint string, runtime bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.New("模型目录地址无效")
	}
	key := strings.TrimSpace(c.APIKey)
	if c.Provider == config.ProviderClaude {
		req.Header.Set("Anthropic-Version", "2023-06-01")
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
	} else if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	// Credentials belong to the configured upstream. Neither redirects nor
	// upstream error pages should be forwarded to the administrator.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("模型服务暂不可达")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		if runtime {
			return errUnsupported
		}
		fallthrough
	default:
		return fmt.Errorf("读取模型列表失败（HTTP %d）", resp.StatusCode)
	}
	const maxSize = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(raw) > maxSize {
		return errors.New("模型列表读取失败或超过大小限制")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		if runtime && strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
			return errUnsupported // gateway served its web app for an unknown path
		}
		return errors.New("模型列表格式无效")
	}
	return nil
}

func (c Client) runtime(ctx context.Context, endpoint string) (List, error) {
	var body struct {
		Models []struct{ Model, Name string } `json:"models"`
	}
	if err := c.fetch(ctx, endpoint, true, &body); err != nil {
		return List{}, err
	}
	if body.Models == nil {
		return List{}, errUnsupported
	}
	list := List{Source: Runtime, Models: make([]string, 0, len(body.Models))}
	seen := make(map[string]bool)
	for _, item := range body.Models {
		name := strings.TrimSpace(item.Model)
		if name == "" {
			name = strings.TrimSpace(item.Name)
		}
		if !seen[name] && ValidName(name) {
			seen[name] = true
			list.Models = append(list.Models, name)
		}
	}
	return list, nil
}

func (c Client) catalog(ctx context.Context, endpoint string) (List, error) {
	cursorKey := "after"
	if c.Provider == config.ProviderClaude {
		cursorKey = "after_id"
	}
	list := List{Source: Catalog, Models: []string{}}
	seenCursors := make(map[string]bool)
	next := endpoint
	for range 20 {
		var page struct {
			Data []struct{ ID string } `json:"data"`
			More bool                  `json:"has_more"`
			Last string                `json:"last_id"`
		}
		if err := c.fetch(ctx, next, false, &page); err != nil {
			return List{}, err
		}
		if page.Data == nil {
			return List{}, errors.New("模型目录缺少 data 列表")
		}
		for _, item := range page.Data {
			if name := strings.TrimSpace(item.ID); ValidName(name) {
				list.Models = append(list.Models, name)
			}
		}
		if !page.More {
			slices.Sort(list.Models)
			list.Models = slices.Compact(list.Models)
			return list, nil
		}
		if page.Last == "" || seenCursors[page.Last] {
			return List{}, errors.New("模型目录分页标记无效")
		}
		seenCursors[page.Last] = true
		next = endpoint + "?" + cursorKey + "=" + url.QueryEscape(page.Last)
	}
	return List{}, errors.New("模型目录分页超过上限")
}
