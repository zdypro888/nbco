package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/evalspec"
	"github.com/zdypro888/nbco/tools"
)

func TestEvalExpenseReportShowsActualReviewerAndHandoff(t *testing.T) {
	f := newEvalFixture("expense")
	call := func(role, name, args string, rejected bool) string {
		t.Helper()
		catalog := tools.EvalCatalog(evalActor(role), false)
		for _, tool := range f.tools(evalspec.Step{Role: role}, catalog) {
			if tool.Name != name {
				continue
			}
			out, err := tool.Handler(t.Context(), json.RawMessage(args))
			if err != nil || tools.ToolResultRejected(out) != rejected {
				t.Fatalf("%s %s: %s %v", role, name, out, err)
			}
			return out
		}
		t.Fatalf("missing %s", name)
		return ""
	}
	call("employee", "record_expense", `{"text":"会议用水已付40元"}`, false)
	const mine = `{"month":"2025-06","id":1001}`
	const team = `{"month":"2025-06","scope":"team","id":1001}`
	call("employee", "expense_report", team, true)
	call("finance", "expense_report", mine, true)
	mustShow := func(role, args string, want ...string) {
		t.Helper()
		out := call(role, "expense_report", args, false)
		for _, piece := range want {
			if !strings.Contains(out, piece) {
				t.Fatalf("missing %q in %s", piece, out)
			}
		}
	}
	mustShow("finance", team, `"can_review":true`, `"team":true`, `"revision":1`, `"owner":"示例员工"`)
	call("finance", "review_expense", `{"id":1001,"revision":1,"action":"return","reason":"补充用途"}`, false)
	mustShow("employee", mine, `"team":false`, `"can_review":false`, `"kind":"returned"`, "补充用途")
	call("finance", "review_expense", `{"id":1001,"revision":2,"action":"confirm","reason":"跳过补充"}`, true)
	call("employee", "review_expense", `{"id":1001,"revision":2,"action":"confirm","reason":"临时会议"}`, false)
	mustShow("finance", `{"scope":"team","status":"pending"}`, "全公司", "已补充说明", "临时会议")
	mustShow("finance", team, `"kind":"resubmitted"`, `"revision":3`)
	call("employee", "review_expense", `{"id":1001,"revision":3,"action":"confirm","reason":"本人确认"}`, true)
	call("finance", "review_expense", `{"id":1001,"revision":3,"action":"confirm","reason":"核实已付"}`, false)
	if state := f.snapshot(); state["posted_minor"] != 4000 || state["returns"] != 1 || state["pending"] != 0 {
		t.Fatal(state)
	}
}
