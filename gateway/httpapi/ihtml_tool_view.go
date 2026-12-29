package httpapi

import (
	"encoding/json"
	"strconv"
	"strings"

	ihtml "github.com/zdypro888/ihtml"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/tools"
)

func ihtmlToolTitle(name string) string {
	if title := ihtmlToolTitles[name]; title != "" {
		return title
	}
	return "调用扩展工具"
}

// A transport-level success may still be a business rejection or a receipt
// for a background job. Only interpret the tool's structured result here.
func ihtmlToolEvent(step ai.Step) ihtml.ChatStreamEvent {
	event := ihtml.ChatStreamEvent{
		Type: ihtml.ChatStreamToolResult, ToolName: step.ToolName, ToolTitle: ihtmlToolTitle(step.ToolName),
		ToolStatus: ihtml.ChatToolSuccess, ModelReady: true,
	}
	message := step.Result
	switch {
	case step.ApprovalRejected:
		event.ToolStatus, message = ihtml.ChatToolCancelled, "已拒绝，未执行该操作。"
	case step.Err != "":
		event.ToolStatus, message = ihtml.ChatToolError, "工具执行失败。"
	case step.Replayed:
		event.ToolStatus, message = ihtml.ChatToolUnknown, "没有重复执行，请查看首次调用的结果。"
	default:
		if result, ok := tools.ParseToolResult(step.Result); ok {
			switch result.Status {
			case "rejected":
				event.ToolStatus, message = ihtml.ChatToolError, result.Message
				if result.ErrorType == "execution_state_unknown" {
					event.ToolStatus = ihtml.ChatToolUnknown
				}
				if strings.TrimSpace(message) == "" {
					message = "请求未通过。"
				}
			case "accepted":
				if result.Completion == ai.ToolCompletionAsynchronous {
					event.ToolStatus, message = ihtml.ChatToolAccepted, result.Message
					if strings.TrimSpace(message) == "" {
						message = "已接收，请稍后查看执行结果。"
					}
				}
			case "succeeded":
				message = result.Message
			case "pending_approval":
				// A legacy textual receipt carries no interactive approval card.
				event.ToolStatus, message = ihtml.ChatToolUnknown, "等待确认，尚未执行。"
			}
		}
	}
	event.ToolSummary = compactIHTMLToolSummary(textfmt.RedactSecrets(message))
	return event
}

type approvalCopy struct {
	field, label, reason string
}

var ihtmlApprovalCopy = map[string]approvalCopy{
	"generate_api_token":     {"", "", "新登录凭据将替换旧凭据。请妥善保存新凭据，旧凭据将失效。"},
	"revoke_api_token":       {"", "", "撤销后，使用这份凭据登录的网页和客户端将失去访问权限。"},
	"create_worker":          {"name", "AI 员工名称", "将创建一个 AI 员工账号并生成一次性工作机绑定码。"},
	"issue_worker_bind_code": {"worker_id", "AI 员工编号", "旧绑定码将失效。新码兑换前，已绑定工作机仍可继续使用。"},
	"disable_user":           {"user_id", "成员编号", "成员将无法继续使用系统，历史记录会保留。"},
	"revoke_worker":          {"worker_id", "AI 员工编号", "将停用该 AI 员工并撤销工作机凭据，历史记录会保留。"},
	"delete_project":         {"project_id", "项目编号", "同时删除该项目下的所有任务。此操作无法撤销。"},
	"delete_knowledge":       {"id", "知识编号", "将删除这条知识。此操作无法撤销。"},
	"delete_role":            {"name", "角色名", "将删除这个角色。请先核对名称。"},
	"remove_info_field":      {"name", "字段名", "移除成员资料中的字段定义，已有数据会保留。"},
	"low_level_db_exec":      {"", "", "将直接修改数据库。请先展开详情核对写入语句和影响范围。"},
	"ui_delete_data":         {"key", "数据键", "将删除该项数据，依赖它的页面可能无法正常显示。"},
	"ui_delete_items":        {"ids", "页面模块", "将移除选定模块。删除前会保存可恢复的工作台快照。"},
	"ui_delete_page":         {"name", "页面名", "将删除页面和所属模块。删除前会保存可恢复的工作台快照。"},
	"ui_rollback":            {"revision_id", "历史版本", "将整个工作台恢复到指定版本，当前版本会保留为快照。"},
}

// The same proposal must render identically across reconnects. Derive the
// target from the stored arguments, never from mutable names or model prose.
func ihtmlApprovalDetails(name string, args json.RawMessage) (string, *ihtml.ToolCallPresentation) {
	spec, ok := ihtmlApprovalCopy[name]
	if !ok {
		return "请核对操作和参数。拒绝后不会执行本次操作。", nil
	}
	view := &ihtml.ToolCallPresentation{ReasonLabel: "操作影响", ConfirmText: "确认" + ihtmlToolTitle(name), CancelText: "拒绝"}
	var fields map[string]json.RawMessage
	if spec.field != "" && json.Unmarshal(args, &fields) == nil {
		if target := ihtmlApprovalTarget(spec.field, fields[spec.field]); target != "" {
			view.Facts = []ihtml.ToolCallFact{{Label: spec.label, Value: clipRunes(textfmt.RedactSecrets(target), 120)}}
		}
	}
	return spec.reason, view
}

func ihtmlApprovalTarget(field string, raw json.RawMessage) string {
	switch field {
	case "id", "project_id", "worker_id", "user_id":
		var id int64
		if json.Unmarshal(raw, &id) == nil && id > 0 {
			return strconv.FormatInt(id, 10)
		}
	case "ids":
		var ids []string
		if json.Unmarshal(raw, &ids) == nil {
			return strings.Join(ids, "、")
		}
	case "name", "revision_id", "key":
		var name string
		if json.Unmarshal(raw, &name) == nil {
			return strings.TrimSpace(name)
		}
	}
	return ""
}
