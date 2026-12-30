package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

func TestPluginApprovalBoundToContract(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	u := mkToolsUser(t, s, "user", false)
	calls := 0
	plugin := ai.Tool{Name: "office__submit", RequiredAction: perm.ActManageWorker, Effect: ai.ToolEffectWrite, ApprovalRequired: true, ApprovalBinding: "v1", GroupSensitive: true,
		InputSchema: obj(map[string]any{"target": p("string", "目标")}, "target"), Handler: func(context.Context, json.RawMessage) (string, error) { calls++; return "submitted", nil }}
	d := Deps{Store: s, Plugins: func() []ai.Tool { return []ai.Tool{plugin} }}
	if namesOf(ForUser(d, u, nil))[plugin.Name] {
		t.Fatal("grant required")
	}
	if err := s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, Action: perm.ActManageWorker, Target: store.TargetAll, UserID: u.ID, GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	if namesOf(staticToolsForScript(d, admin))[plugin.Name] || namesOf(StripApprovalRequired(ForUser(d, admin, nil)))[plugin.Name] || namesOf(StripGroupSensitive(ForUser(d, u, nil)))[plugin.Name] {
		t.Fatal("confirmation bypass")
	}
	call := func(turn int64) string {
		tool := scriptAuditFindTool(t, ForUser(d, u, nil), plugin.Name)
		out, err := tool.Handler(WithApprovalTurn(ctx, 18, turn), json.RawMessage(`{"target":"example"}`))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := call(1); !strings.Contains(out, "pending_approval") || calls != 0 {
		t.Fatal(out)
	}
	plugin.ApprovalBinding = "v2"
	if out := call(2); !strings.Contains(out, "pending_approval") || calls != 0 {
		t.Fatal(out)
	}
	if out := call(3); out != "submitted" || calls != 1 {
		t.Fatal(out)
	}
}
