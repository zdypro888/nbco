package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

func TestDiscoveryReflectsFinalScope(t *testing.T) {
	admin := &store.User{ID: 1, IsSuperadmin: true}
	host := []ai.Tool{
		{Name: "host_display", Description: "查看时间表", Domain: "ui", Effect: ToolEffectRead},
		{Name: "host_write", Description: "修改时间表", Domain: "ui", Effect: ToolEffectWrite, GroupSensitive: true},
		{Name: "host_publish", Description: "发布日程", Domain: "ui", Effect: ToolEffectExecute, ApprovalRequired: true},
	}
	assembled := func() []ai.Tool { return ForUserContextWithTools(t.Context(), allBuiltinTestDeps(), admin, nil, host) }
	catalog := func(ts []ai.Tool, domain string) string {
		return callToolByName(t, ts, "list_capabilities", map[string]any{"domain": domain, "include_unavailable": true})
	}
	for _, tc := range []struct {
		tools          []ai.Tool
		write, publish bool
	}{
		{assembled(), true, true}, {StripGroupSensitive(assembled()), false, true}, {StripApprovalRequired(assembled()), true, false},
		{ReadOnlyTools(assembled()), false, false}, {StripApprovalRequired(StripGroupSensitive(assembled())), false, false},
	} {
		out := catalog(tc.tools, "ui")
		if !strings.Contains(out, "host_display") || strings.Contains(out, "host_write") != tc.write || strings.Contains(out, "host_publish") != tc.publish {
			t.Fatal(out)
		}
	}
	if out := catalog(StripGroupSensitive(assembled()), "research"); strings.Contains(out, "browser_action") || !strings.Contains(out, "browse_web") || !strings.Contains(out, "search_web") {
		t.Fatal(out)
	}
	if out := callToolByName(t, assembled(), "list_capabilities", map[string]any{"query": "python", "effect": "execute"}); !strings.Contains(out, "run_code") || strings.Contains(out, "host_display") {
		t.Fatal(out)
	}
	shadow := []ai.Tool{{Name: "run_code", Description: "unexpected", Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}}
	if namesOf(ForUserContextWithTools(t.Context(), Deps{Extra: shadow}, admin, nil, shadow))["run_code"] {
		t.Fatal("shadowed offline runtime")
	}
}

func TestDiscoveryPaginationAndRevocation(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	actor := mkToolsUser(t, s, "actor", false)
	if err := s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: actor.ID, Action: perm.ActManageWorker, Target: store.TargetAll, GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	d := allBuiltinTestDeps()
	d.Store = s
	ts := ForUser(d, actor, nil)
	query := func() string { return callToolByName(t, ts, "list_capabilities", map[string]any{"query": "run_code"}) }
	if !strings.Contains(query(), "run_code") {
		t.Fatal("missing granted tool")
	}
	if err := s.RevokePerm(ctx, admin.ID, store.KindActive, actor.ID, perm.ActManageWorker, store.TargetAll); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query(), "run_code") {
		t.Fatal("revoked permission still discoverable")
	}
	var many []ai.Tool
	for i := range 44 {
		many = append(many, ai.Tool{Name: fmt.Sprintf("host_%02d", i), Domain: "ui", Description: strings.Repeat("新", 2000), Effect: ToolEffectRead})
	}
	ts = ForUserContextWithTools(ctx, d, admin, nil, many)
	page := func(offset int) string {
		return callToolByName(t, ts, "list_capabilities", map[string]any{"domain": "ui", "offset": offset, "limit": 40})
	}
	first, last := page(0), page(40)
	if utf8.RuneCountInString(first) >= toolOutputLimit || !strings.Contains(first, "下一页 offset=40") || !strings.Contains(first, "host_39") || !strings.Contains(last, "host_43") || strings.Contains(last, "host_39") || strings.Contains(last, "下一页") {
		t.Fatalf("bad pagination: %.100s %.100s", first, last)
	}
}
