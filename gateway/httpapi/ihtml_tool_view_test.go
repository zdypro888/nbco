package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	ihtml "github.com/zdypro888/ihtml"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestIHTMLKnownOperationsHaveReadableTitles(t *testing.T) {
	caps, err := tools.CapabilityRegistry(t.Context(), tools.Deps{}, &store.User{ID: 1, IsSuperadmin: true, Status: store.UserActive}, true)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, approval bool) {
		t.Helper()
		if title := ihtmlToolTitles[name]; title == "" || title == name {
			t.Errorf("missing user-facing title for %s", name)
		}
		if approval && ihtmlApprovalCopy[name].reason == "" {
			t.Errorf("no explanation for %s", name)
		}
	}
	check("tool_search", false)
	for _, c := range caps {
		check(c.Name, c.ApprovalRequired)
	}
	for _, item := range ihtmlAgentTools(nil, ihtmlAgentToolOptions{}) {
		check(item.Name, item.ApprovalRequired)
	}
}

func TestIHTMLResultUsesBusinessStatus(t *testing.T) {
	for _, tc := range []struct {
		step            ai.Step
		status, summary string
	}{
		{ai.Step{Result: "已更新"}, ihtml.ChatToolSuccess, "已更新"},
		{ai.Step{Result: `{"status":"rejected","message":"版本已更新。","error_type":"revision_conflict"}`}, ihtml.ChatToolError, "版本已更新。"},
		{ai.Step{Result: `{"status":"accepted","message":"等待取件。","completion":"asynchronous"}`, Completion: ai.ToolCompletionAsynchronous}, ihtml.ChatToolAccepted, "等待取件。"},
		{ai.Step{Result: `{"status":"succeeded","message":"已保存。","data":{"id":1}}`}, ihtml.ChatToolSuccess, "已保存。"},
		{ai.Step{Result: `{"status":"rejected","message":"等待核实。","error_type":"execution_state_unknown"}`}, ihtml.ChatToolUnknown, "等待核实。"},
		{ai.Step{Result: `{"status":"rejected","message":"未执行。","error_type":"approval_changed"}`}, ihtml.ChatToolCancelled, "未执行。"},
		{ai.Step{Result: `{"status":"rejected","message":"未执行。","error_type":"tool_changed"}`}, ihtml.ChatToolCancelled, "未执行。"},
		{ai.Step{Result: `{"status":"pending_approval"}`}, ihtml.ChatToolUnknown, "等待确认，尚未执行。"},
		{ai.Step{Result: `{"status":"accepted","completion":"asynchronous"}`}, ihtml.ChatToolAccepted, "已接收，请稍后查看执行结果。"},
		{ai.Step{ApprovalRejected: true, Err: "internal", Result: "test"}, ihtml.ChatToolCancelled, "已拒绝，未执行该操作。"},
		{ai.Step{Replayed: true}, ihtml.ChatToolUnknown, "没有重复执行，请查看首次调用的结果。"},
		{ai.Step{Err: "technical details"}, ihtml.ChatToolError, "工具执行失败。"},
	} {
		tc.step.ToolName = "create_project"
		result := ihtmlToolEvent(tc.step)
		if result.Type != ihtml.ChatStreamToolResult || result.ToolName != tc.step.ToolName || result.ToolTitle != "创建项目" || result.ToolStatus != tc.status || result.ToolSummary != tc.summary {
			t.Errorf("status %q summary %q: %+v", tc.status, tc.summary, result)
		}
	}
}

func TestIHTMLApprovalIdentifiesTargetOnReconnect(t *testing.T) {
	tool := store.ConversationApprovalTool{ToolName: "delete_project", InterruptID: "one", Args: json.RawMessage(`{"project_id":102,"note":"unrelated note"}`)}
	p := store.ConversationApproval{ID: 8, TurnID: 9, ConsentKey: []byte(strings.Repeat("x", 32)), ExpiresAt: time.Now().Add(time.Minute), Tools: []store.ConversationApprovalTool{tool}}
	card, err := signedIHTMLApprovalCard(&p, tool, 2)
	if err != nil {
		t.Fatal(err)
	}
	if card.Title != "删除项目及全部任务" || !strings.Contains(card.Reason, "无法撤销") || card.Presentation == nil || len(card.Presentation.Facts) != 1 || card.Presentation.Facts[0] != (ihtml.ToolCallFact{Label: "项目编号", Value: "102"}) {
		t.Fatal("missing impact or target")
	}
	data, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var restored ihtml.ProposedToolCall
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if err := verifyIHTMLApprovalCard([]store.ConversationApproval{p}, 2, &restored); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, value, want string }{
		{"ids", `["panel_1","panel_2"]`, "panel_1、panel_2"},
		{"project_id", `{"unexpected":"key"}`, ""},
		{"project_id", `-999`, ""},
		{"name", `"测试\/工作机"`, "测试/工作机"},
		{"unknown", `"ignored"`, ""},
	} {
		if got := ihtmlApprovalTarget(tc.field, json.RawMessage(tc.value)); got != tc.want {
			t.Errorf("%s: got %q", tc.field, got)
		}
	}
}

func TestIHTMLResearchAndScriptPresentations(t *testing.T) {
	for _, tc := range []struct{ tool, raw, want, status string }{
		{"search_web", `{"results":[{"snippet":"raw-data"}]}`, "1 条公开资料", ihtml.ChatToolSuccess},
		{"run_code", `{"exit_code":0,"stdout":"raw-data","artifacts":[{"name":"a.csv"}]}`, "1 个文件", ihtml.ChatToolSuccess},
		{"browse_web", `{"exit_code":0,"page":{"title":"示例","text":"raw-data"}}`, "已读取网页 示例", ihtml.ChatToolSuccess},
		{"browser_action", `{"status":"rejected","error_type":"submission_uncertain","message":"请核实回执"}`, "请核实回执", ihtml.ChatToolUnknown},
	} {
		e := ihtmlToolEvent(ai.Step{ToolName: tc.tool, Result: tc.raw})
		if e.ToolStatus != tc.status || !strings.Contains(e.ToolSummary, tc.want) || strings.Contains(e.ToolSummary, "raw-data") || e.ToolTitle == "调用扩展工具" {
			t.Fatalf("%s %+v", tc.tool, e)
		}
	}
	for _, tc := range []struct{ name, raw, action, fact string }{
		{"enable_script_tool", `{"id":92,"version":8,"enabled":true}`, "确认启用", "v8"},
		{"enable_script_tool", `{"id":92,"version":9,"enabled":false}`, "确认停用", "v9"},
		{"browser_action", `{"url":"https://example.org/","submit":{"url":"https://example.org/add","body":"a=b"}}`, "确认操作并提交", "https://example.org/add"},
	} {
		msg, p := ihtmlApprovalDetails(tc.name, json.RawMessage(tc.raw))
		if msg == "" || p == nil || len(p.Facts) != 3 || p.Facts[1].Value != tc.fact || p.ConfirmText != tc.action {
			t.Fatalf("%s %s %+v", tc.name, msg, p)
		}
	}
}

func TestIHTMLWorkspaceResultsExposeOnlyVerifiedPageKeys(t *testing.T) {
	for _, tc := range []struct{ name, raw, status, result string }{
		{"ui_publish_page", `{"ok":true,"committed":true,"verified":true,"registered":true,"page":{"name":"mine","title":"private"},"workspace_url":"https://private.example","design_review":{"summary":"private"}}`, ihtml.ChatToolSuccess, `{"workspace_pages":["mine"]}`},
		{"ui_publish_page", `{"ok":false,"committed":false,"design_review":{"verdict":"revise","issues":["private"]}}`, ihtml.ChatToolError, ""},
		{"ui_publish_page", `{"ok":true,"committed":true,"verified":false,"page":"mine"}`, ihtml.ChatToolUnknown, ""},
		{"ui_publish_page", `{"ok":true,"committed":true,"verified":true,"registered":true,"page":{"name":"../private"}}`, ihtml.ChatToolUnknown, ""},
		{"ui_apply_items", `{"ok":true,"workspace_urls":{"two":"private","one":"private","../private":"private"}}`, ihtml.ChatToolSuccess, `{"workspace_pages":["one","two"]}`},
		{"ui_inspect_page", `{"registered":true,"page":{"name":"mine"},"recent_errors":["private"]}`, ihtml.ChatToolSuccess, ""},
		{"ui_get_data", `{"key":"private","value":"private"}`, ihtml.ChatToolSuccess, ""},
		{"ui_get_item", `{"content":"private"}`, ihtml.ChatToolSuccess, ""},
		{"ui_put_data", `{"ok":true,"committed":true,"verified":false,"verification_error":"private"}`, ihtml.ChatToolUnknown, ""},
	} {
		event := ihtmlToolEvent(ai.Step{ToolName: tc.name, Result: tc.raw})
		if event.ToolStatus != tc.status || string(event.ToolResult) != tc.result || strings.Contains(event.ToolSummary, "private") {
			t.Errorf("%s: %#v", tc.name, event)
		}
		for _, step := range []ai.Step{{ToolName: tc.name, Result: tc.raw, Replayed: true}, {ToolName: tc.name, Result: tc.raw, ApprovalRejected: true}, {ToolName: tc.name, Result: tc.raw, Err: "error"}} {
			if v := ihtmlToolEvent(step); len(v.ToolResult) != 0 || v.ToolStatus == ihtml.ChatToolSuccess {
				t.Errorf("unexecuted result %#v", v)
			}
		}
	}
}
