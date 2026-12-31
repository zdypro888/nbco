package mcptools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
)

func newTestServer(t *testing.T) (*mcp.Server, string) {
	t.Helper()
	m := mcp.NewServer(&mcp.Implementation{Name: "example", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return m }, nil))
	t.Cleanup(srv.Close)
	return m, srv.URL
}

func addOperation(m *mcp.Server, name, desc string, calls *atomic.Int32) {
	m.AddTool(&mcp.Tool{Name: name, Description: desc, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: desc}}, IsError: name == "failure"}, nil
		})
}

func waitCatalog(t *testing.T, c *Catalog, check func(map[string]ai.Tool) bool) map[string]ai.Tool {
	t.Helper()
	timeout := time.After(6 * time.Second)
	for {
		got := map[string]ai.Tool{}
		for _, tool := range c.Tools() {
			got[tool.Name] = tool
		}
		if check(got) {
			return got
		}
		select {
		case <-timeout:
			t.Fatalf("catalog never reached expected state, got %d tools", len(got))
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestLiveCatalog(t *testing.T) {
	m, url := newTestServer(t)
	var calls atomic.Int32
	for _, name := range []string{"find", "failure", "post", "excluded"} {
		addOperation(m, name, "original", &calls)
	}
	srv := config.MCPServer{Name: "office", URL: url, RequiredAction: "work", AllowInGroups: true, Tools: config.MCPToolPolicies{"find": "read", "post": "write", "failure": "read", "later": "execute"}}
	c := Watch(t.Context(), []config.MCPServer{srv})
	defer c.Close()
	got := waitCatalog(t, c, func(m map[string]ai.Tool) bool { return len(m) == 3 })
	find, post := got["office__find"], got["office__post"]
	if find.Effect != "read" || find.GroupSensitive || find.ApprovalRequired || post.Effect != "write" || !post.GroupSensitive || !post.ApprovalRequired || post.RequiredAction != "work" || post.ApprovalBinding == "" {
		t.Fatal("lost operator policy")
	}
	run := func(tool ai.Tool) (string, error) { return tool.Handler(t.Context(), json.RawMessage(`{}`)) }
	if v, e := run(find); e != nil || v != "original" {
		t.Fatal(v, e)
	}
	if _, e := run(got["office__failure"]); e == nil {
		t.Fatal("upstream failure counted as success")
	}
	m.RemoveTools("find")
	addOperation(m, "post", "replacement", &calls)
	addOperation(m, "later", "new", &calls)
	got = waitCatalog(t, c, func(m map[string]ai.Tool) bool {
		return len(m) == 3 && m["office__later"].ApprovalRequired && strings.Contains(m["office__post"].Description, "replacement")
	})
	for _, old := range []ai.Tool{find, post} {
		_, err := run(old)
		if rejected, ok := err.(*ai.ToolRejection); !ok || rejected.Code != "tool_changed" {
			t.Fatal("stale call allowed", old.Name)
		}
	}
	if post.ApprovalBinding == got["office__post"].ApprovalBinding || calls.Load() != 2 {
		t.Fatal("stale call reached upstream or unchanged approval")
	}
	if v, e := run(got["office__post"]); e != nil || v != "replacement" {
		t.Fatal(v, e)
	}
	c.Close()
	if _, e := run(got["office__post"]); e == nil || len(c.Tools()) > 0 {
		t.Fatal("catalog remained callable after closing")
	}
}

func TestCatalogRecovery(t *testing.T) {
	m := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1"}, nil)
	var calls atomic.Int32
	addOperation(m, "process", "done", &calls)
	var online atomic.Bool
	var first atomic.Bool
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return m }, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !online.Load() {
			first.Store(true)
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	s := &source{server: config.MCPServer{Name: "docs", URL: server.URL}, changed: make(chan struct{}, 1)}
	c := &Catalog{sources: []*source{s}, cancel: cancel}
	c.wg.Go(func() { s.watch(ctx, 200*time.Millisecond, 60*time.Millisecond) })
	defer c.Close()
	waitCatalog(t, c, func(m map[string]ai.Tool) bool { return first.Load() && len(m) == 0 })
	online.Store(true)
	live := waitCatalog(t, c, func(m map[string]ai.Tool) bool { return len(m) == 1 })["docs__process"]
	if _, e := live.Handler(ctx, json.RawMessage(`{}`)); e != nil {
		t.Fatal(e)
	}
	online.Store(false)
	_, err := live.Handler(ctx, json.RawMessage(`{}`))
	if outcome, ok := err.(*ai.ToolRejection); !ok || outcome.Code != "execution_state_unknown" {
		t.Fatal("missing uncertain outcome", err)
	}
	waitCatalog(t, c, func(m map[string]ai.Tool) bool { return len(m) == 0 })
	online.Store(true)
	waitCatalog(t, c, func(m map[string]ai.Tool) bool { return len(m) == 1 })
	if calls.Load() != 1 {
		t.Fatal("action replayed")
	}
}

func TestConnectLegacyCatalogAndClose(t *testing.T) {
	m, url := newTestServer(t)
	var calls atomic.Int32
	addOperation(m, "one", "1", &calls)
	addOperation(m, "two", "2", &calls)
	tools, closeFn, err := Connect(t.Context(), config.MCPServer{Name: "docs", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if len(tools) != 2 || tools[0].Effect != "execute" || !tools[0].GroupSensitive || tools[0].RequiredAction != "superadmin" {
		t.Fatal("legacy defaults or pagination")
	}
	closeFn()
	if _, err := tools[0].Handler(t.Context(), json.RawMessage(`{}`)); err == nil || calls.Load() != 0 {
		t.Fatal("called after close")
	}
}
