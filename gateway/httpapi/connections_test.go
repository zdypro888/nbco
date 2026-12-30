package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
	"github.com/zdypro888/nbco/mcptools"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestExternalAccountConsent(t *testing.T) {
	ctx := t.Context()
	db, admin, member := openAdminAPIFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	key, err := db.IssueAPIToken(ctx, member.ID)
	must(err)
	adminKey, err := db.IssueAPIToken(ctx, admin.ID)
	must(err)
	upstream := mcp.NewServer(&mcp.Implementation{Name: "account-fixture", Version: "1"}, nil)
	var calls atomic.Int32
	for _, name := range []string{"get", "send", "hidden"} {
		upstream.AddTool(&mcp.Tool{Name: name, Description: "upstream-only-data", InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				calls.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "external ok"}}}, nil
			})
	}
	mock := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(mock.Close)
	cfg := config.MCPServer{Name: "library", UserID: member.ID, AccountLabel: "项目专用账号", AccessDescription: "仅测试文件",
		RequiredAction: perm.ActUseToolbox, Headers: map[string]string{"X-Fixture": "not-a-real-account"}, Tools: config.MCPToolPolicies{"get": "read", "send": "write"}, URL: mock.URL}
	var active []ai.Tool
	connect := func() {
		t.Helper()
		list, closeServer, err := mcptools.Connect(ctx, cfg)
		must(err)
		t.Cleanup(closeServer)
		active = list
	}
	connect()
	declared := *active[0].Connection
	declared.Scope = ""
	d := tools.Deps{Store: db, Plugins: func() []ai.Tool { return active }, Accounts: []ai.ToolConnection{declared}}
	serve := (&Server{store: db, deps: d}).Handler()
	request := func(token string, body any, want int) []tools.ConnectionView {
		t.Helper()
		method := "GET"
		if body != nil {
			method = "POST"
		}
		raw, err := json.Marshal(body)
		must(err)
		req := httptest.NewRequest(method, "/api/me/connections", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		serve.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal(w.Code, w.Body.String())
		}
		for _, secret := range []string{mock.URL, "upstream-only-data", "not-a-real-account", "X-Fixture", "hidden"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("unreviewed metadata in response")
			}
		}
		var result struct{ Connections []tools.ConnectionView }
		must(json.Unmarshal(w.Body.Bytes(), &result))
		return result.Connections
	}
	view := func() tools.ConnectionView {
		t.Helper()
		vs := request(key, nil, 200)
		if len(vs) != 1 {
			t.Fatal(vs)
		}
		return vs[0]
	}
	decide := func(v tools.ConnectionView, on bool, want int) {
		t.Helper()
		request(key, map[string]any{"name": v.Name, "revision": v.Revision, "enable": on, "preview": v.Preview, "confirmed": true}, want)
	}
	grant := func() {
		must(db.GrantPerm(ctx, store.Grant{Kind: store.KindActive, Action: perm.ActUseToolbox, Target: store.TargetAll, UserID: member.ID, GrantedBy: admin.ID}))
	}
	find := func(ts []ai.Tool, name string) *ai.Tool {
		t.Helper()
		for _, tool := range ts {
			if tool.Name == name {
				return &tool
			}
		}
		return nil
	}
	visible := func() []ai.Tool { return tools.ForUserContext(ctx, d, member, nil) }
	if len(request(key, nil, 200)) != 0 || len(request(adminKey, nil, 200)) != 0 {
		t.Fatal("private metadata exposed")
	}
	grant()
	initial := view()
	if initial.Enabled || !initial.Personal || len(initial.Operations) != 2 || !initial.Operations[1].Approval || !initial.Available || initial.Preview == "" {
		t.Fatal(initial)
	}
	if find(visible(), "library__get") != nil {
		t.Fatal("missing consent")
	}
	request(adminKey, map[string]any{"name": cfg.Name, "revision": 0, "enable": true, "preview": initial.Preview, "confirmed": true}, 403)
	decide(initial, true, 200)
	decide(initial, true, 409)
	caps, err := tools.CapabilityRegistry(ctx, d, admin, true)
	must(err)
	for _, c := range caps {
		if strings.HasPrefix(c.Name, "library__") {
			t.Fatal("private account in administrator catalog")
		}
	}
	read, send := find(visible(), "library__get"), find(visible(), "library__send")
	if read == nil || send == nil || !read.AuditMetadataOnly || find(tools.StripGroupSensitive(visible()), "library__get") != nil ||
		find(tools.StripApprovalRequired(visible()), "library__send") != nil || find(tools.ForUser(d, admin, nil), "library__get") != nil {
		t.Fatal("bad tool scope")
	}
	invoke := func(tool *ai.Tool, turn int64) string {
		t.Helper()
		out, err := tool.Handler(tools.WithApprovalTurn(ctx, 15, turn), json.RawMessage("{}"))
		must(err)
		return out
	}
	if invoke(read, 1) != "external ok" || !strings.Contains(invoke(send, 2), "pending_approval") || calls.Load() != 1 {
		t.Fatal("bad dispatch")
	}
	old := view()
	if !old.Enabled || !old.CanDisconnect {
		t.Fatal(old)
	}
	active = nil
	if offline := view(); offline.Available || !offline.CanDisconnect {
		t.Fatal(offline)
	} else {
		decide(offline, false, 200)
	}
	connect()
	if find(visible(), "library__get") != nil {
		t.Fatal("reconnected without consent")
	}
	if _, err := read.Handler(ctx, json.RawMessage("{}")); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("cached tool not invalidated", err)
	}
	decide(old, true, 409)
	decide(view(), true, 200)
	if !strings.Contains(invoke(find(visible(), "library__send"), 3), "pending_approval") || calls.Load() != 1 {
		t.Fatal("old approval crossed withdrawal")
	}
	if invoke(find(visible(), "library__send"), 4) != "external ok" || calls.Load() != 2 {
		t.Fatal("confirmed tool failed")
	}
	cfg.Tools = map[string]string{"get": "read"}
	connect()
	revised := view()
	if find(visible(), "library__get") != nil || revised.Enabled || revised.Preview == old.Preview {
		t.Fatal("changed scope silently retained")
	}
	stale := revised
	stale.Preview = old.Preview
	decide(stale, true, 409)
	decide(revised, true, 200)
	must(db.RevokePerm(ctx, admin.ID, store.KindActive, member.ID, perm.ActUseToolbox, store.TargetAll))
	if find(visible(), "library__get") != nil {
		t.Fatal("lost grant still usable")
	}
	if lost := view(); !lost.CanDisconnect || lost.Account != "" {
		t.Fatal(lost)
	} else {
		decide(lost, false, 200)
	}
	grant()
	cfg.UserID = 0
	cfg.Name = "shared"
	connect()
	v := request(key, nil, 200)
	var shared *tools.ConnectionView
	for _, item := range v {
		if item.Name == "shared" {
			shared = &item
		}
	}
	if shared == nil || !shared.Enabled || shared.Personal {
		t.Fatal("legacy team default")
	}
	decide(*shared, false, 200)
	if find(visible(), "shared__get") != nil || find(tools.ForUser(d, admin, nil), "shared__get") == nil {
		t.Fatal("team opt-out affected another actor")
	}
}
