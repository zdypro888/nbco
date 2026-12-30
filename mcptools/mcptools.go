// Package mcptools 把外部 MCP server（Streamable HTTP）的工具适配成 ai.Tool。
//
// 库的统一：MCP 的 server 与 client 都用官方 modelcontextprotocol/go-sdk。
// 刻意不用 eino-ext 的 mcp 组件 —— 它只有 client 能力且底层是另一个
// MCP 库（mark3labs/mcp-go），会造成同一协议两套依赖。适配成 ai.Tool 后，
// eino / claude CLI / codex CLI 三个引擎与对外 MCP 端点全部自然复用。
package mcptools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
	"github.com/zdypro888/nbco/textfmt"
)

// Connect returns one complete snapshot for embedders without a live catalog.
func Connect(ctx context.Context, srv config.MCPServer) ([]ai.Tool, func(), error) {
	s := &source{server: srv}
	if err := s.refresh(ctx); err != nil {
		return nil, nil, fmt.Errorf("MCP %s: %w", srv.Name, err)
	}
	return s.current.Load().tools, s.disconnect, nil
}

var errConnect = errors.New("连接失败")

func (s *source) list(ctx context.Context, session *mcp.ClientSession) (*snapshot, error) {
	set := &snapshot{session: session, bindings: map[string]string{}}
	cursors := map[string]bool{}
	for cursor := ""; ; {
		if cursors[cursor] || len(cursors) >= 256 {
			return nil, errors.New("工具目录分页异常")
		}
		cursors[cursor] = true
		page, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil || page == nil {
			return nil, errors.New("无法读取工具目录")
		}
		for _, t := range page.Tools {
			if t == nil {
				return nil, errors.New("工具定义为空")
			}
			effect, allowed := s.server.Tools[t.Name]
			if s.server.Tools == nil {
				effect = ai.ToolEffectExecute
			} else if !allowed {
				continue
			}
			if effect != ai.ToolEffectRead && effect != ai.ToolEffectWrite && effect != ai.ToolEffectExecute {
				return nil, errors.New("工具权限配置无效")
			}
			adapted, err := s.adapt(t, effect)
			if err != nil {
				return nil, err
			}
			if _, ok := set.bindings[adapted.Name]; ok {
				return nil, errors.New("外部工具适配后重名")
			}
			if len(set.tools) >= 4096 {
				return nil, errors.New("外部工具过多，请配置 tools 选取需要的工具")
			}
			set.bindings[adapted.Name] = adapted.ApprovalBinding
			set.tools = append(set.tools, adapted)
		}
		cursor = page.NextCursor
		if cursor == "" {
			// Member consent applies to the complete reviewed set. An added
			// operation or a definition change requires fresh authorization.
			data, err := json.Marshal(set.bindings)
			if err != nil {
				return nil, errors.New("无法识别工具目录")
			}
			set.scope = fmt.Sprintf("%x", sha256.Sum256(data))
			for i := range set.tools {
				set.tools[i].Connection.Scope = set.scope
			}
			return set, nil
		}
	}
}

func (s *source) adapt(t *mcp.Tool, effect string) (ai.Tool, error) {
	srv := s.server
	name, err := externalToolName(srv.Name, t.Name)
	if err != nil {
		return ai.Tool{}, err
	}
	account := s.account()
	required := account.RequiredAction
	if srv.UserID < 0 || srv.UserID > 0 && (srv.Tools == nil || srv.AllowInGroups || srv.AccountLabel == "" || srv.AccessDescription == "") {
		return ai.Tool{}, errors.New("个人连接配置不完整")
	}
	schema := toSchemaMap(t.InputSchema)
	if schema["type"] != "object" {
		return ai.Tool{}, errors.New("外部工具参数必须为对象")
	}
	// Only operator configuration grants read-only or group access. Upstream
	// annotations are hints, never proof that a call has no side effects.
	reviewed := srv.Tools != nil
	confirm := reviewed && effect != ai.ToolEffectRead
	def, err := json.Marshal([]any{srv.URL, srv.Headers, account, srv.AllowInGroups, effect, confirm, t.Name, t.Description, schema})
	if err != nil {
		return ai.Tool{}, errors.New("无法识别外部工具定义")
	}
	binding := fmt.Sprintf("%x", sha256.Sum256(def))
	display := srv.Name
	if account.Label != "" {
		display += " · " + account.Label
	}
	return ai.Tool{
		Name: name, Description: fmt.Sprintf("[外部工具·%s] %s", display, t.Description),
		Effect: effect, RequiredAction: required, GroupSensitive: !srv.AllowInGroups || confirm,
		ApprovalRequired: confirm, ApprovalBinding: binding, InputSchema: schema,
		Connection: &account, AuditMetadataOnly: account.UserID != 0,
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			set := s.current.Load()
			if set == nil || set.bindings[name] != binding || set.scope != account.Scope {
				return "", &ai.ToolRejection{Code: "tool_changed", Message: "外部工具不可用或已变更，本次操作未执行。请重新加载工具目录。"}
			}
			res, err := set.session.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
			if err != nil || res == nil {
				s.notify()
				if effect == ai.ToolEffectRead {
					return "", &ai.ToolRejection{Code: "read_unavailable", Message: "外部服务通信中断，未取得查询结果。"}
				}
				return "", &ai.ToolRejection{Code: "execution_state_unknown", Message: "外部服务通信中断，无法确认操作是否生效。请先核对外部记录，避免重复执行。"}
			}
			text := contentText(res.Content, res.StructuredContent)
			if res.IsError {
				return "", fmt.Errorf("外部工具 %s 执行失败，%s", name, textfmt.TruncateRunes(textfmt.RedactSecrets(text), 1600))
			}
			return text, nil
		},
	}, nil
}

// externalToolName maps arbitrary MCP names to the portable function-name
// subset accepted by OpenAI-compatible and Claude-compatible model APIs.
// A hash suffix preserves identity whenever normalization or truncation occurs.
func externalToolName(server, upstream string) (string, error) {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return "", fmt.Errorf("上游名称为空")
	}
	raw := server + "__" + upstream
	var b strings.Builder
	b.Grow(len(raw))
	changed := false
	for _, r := range raw {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
		changed = true
	}
	name := b.String()
	const maxNameBytes = 64
	if !changed && len(name) <= maxNameBytes {
		return name, nil
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := fmt.Sprintf("_%x", sum[:5])
	prefixLimit := maxNameBytes - len(suffix)
	if len(name) > prefixLimit {
		name = name[:prefixLimit]
	}
	name = strings.TrimRight(name, "_-")
	if name == "" {
		name = "tool"
	}
	return name + suffix, nil
}

// toSchemaMap 把 client 侧收到的 InputSchema（any）规整为 map。
func toSchemaMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	raw, err := json.Marshal(v)
	if err == nil {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m != nil {
			return m
		}
	}
	return nil
}

func contentText(content []mcp.Content, structured any) string {
	var b strings.Builder
	for _, c := range content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	if structured != nil {
		if raw, err := json.Marshal(structured); err == nil {
			return string(raw)
		}
	}
	return "（无文本结果）"
}

// headerTransport 给每个请求追加固定 header。
type headerTransport struct {
	headers map[string]string
}

func (h *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header = req.Header.Clone()
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}
