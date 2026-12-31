package httpapi

import (
	"encoding/json"
	"slices"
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
	if service, op, ok := strings.Cut(name, "__"); ok && service != "" && op != "" {
		return "外部工具 · " + clipRunes(textfmt.RedactSecrets(name), 64)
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
				switch result.ErrorType {
				case "execution_state_unknown", "submission_uncertain":
					event.ToolStatus = ihtml.ChatToolUnknown
				case "tool_changed", "approval_changed":
					event.ToolStatus = ihtml.ChatToolCancelled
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
		} else if strings.HasPrefix(step.ToolName, "ui_") && ihtmlToolTitles[step.ToolName] != "" {
			message = ihtmlWorkspaceResult(&event, step.Result)
		} else {
			message = ihtmlResearchSummary(step.ToolName, message)
		}
	}
	event.ToolSummary = compactIHTMLToolSummary(textfmt.RedactSecrets(message))
	return event
}

// Forward only validated registry keys, never item code, saved JSON, model
// feedback or a URL. The browser must resolve them against its own registry.
func ihtmlWorkspaceResult(event *ihtml.ChatStreamEvent, raw string) string {
	var receipt struct {
		OK, Committed, Verified, Registered bool
		Page                                json.RawMessage
		URLs                                map[string]string `json:"workspace_urls"`
	}
	names := []string{}
	summary := "页面模块已更新。"
	switch event.ToolName {
	case "ui_publish_page":
		// A committed but unreadable publication carries a string page name.
		// It must not be retried as if the write had failed.
		if json.Unmarshal([]byte(raw), &receipt) != nil || !receipt.Committed {
			event.ToolStatus = ihtml.ChatToolError
			return "页面未发布，请检查参数或设计审查意见。"
		}
		var page ihtml.Page
		if !receipt.OK || !receipt.Verified || !receipt.Registered || json.Unmarshal(receipt.Page, &page) != nil ||
			ihtml.ValidatePageName(page.Name) != nil {
			event.ToolStatus = ihtml.ChatToolUnknown
			return "页面已提交，仍需核对保存结果。"
		}
		names = append(names, page.Name)
		summary = "页面已发布，已核对保存结果。"
	case "ui_apply_items":
		if json.Unmarshal([]byte(raw), &receipt) != nil || !receipt.OK {
			event.ToolStatus = ihtml.ChatToolError
			return "页面模块未更新。"
		}
		for name := range receipt.URLs {
			if ihtml.ValidatePageName(name) == nil {
				names = append(names, name)
			}
		}
		slices.Sort(names)
	case "ui_put_data":
		if json.Unmarshal([]byte(raw), &receipt) != nil || !receipt.Committed {
			event.ToolStatus = ihtml.ChatToolError
			return "页面数据未保存。"
		}
		if !receipt.Verified {
			event.ToolStatus = ihtml.ChatToolUnknown
			return "页面数据已提交，仍需核对保存结果。"
		}
		return "已核对保存的页面数据。"
	case "ui_inspect_page":
		if json.Unmarshal([]byte(raw), &receipt) != nil || !receipt.Registered {
			event.ToolStatus = ihtml.ChatToolUnknown
			return "未找到已登记的页面。"
		}
		return "已核对页面登记信息。"
	default:
		if !json.Valid([]byte(raw)) {
			event.ToolStatus = ihtml.ChatToolError
			return "未取得有效的操作结果。"
		}
		return "操作完成。"
	}
	if len(names) > 0 {
		event.ToolResult, _ = json.Marshal(map[string][]string{"workspace_pages": names[:min(len(names), 8)]})
	}
	return summary
}

// Keep raw page content, generated code and search snippets out of the activity
// strip. A successful HTTP response alone is not a business confirmation.
func ihtmlResearchSummary(name, raw string) string {
	switch name {
	case "search_web":
		var report struct{ Results []json.RawMessage }
		if json.Unmarshal([]byte(raw), &report) == nil && report.Results != nil {
			return "找到 " + strconv.Itoa(len(report.Results)) + " 条公开资料，引用前需核对原文。"
		}
	case "run_code", "browse_web", "browser_action":
		var report struct {
			ExitCode  *int `json:"exit_code"`
			Page      *struct{ Title string }
			Artifacts []struct{ Name string }
			Notice    string
		}
		if json.Unmarshal([]byte(raw), &report) != nil || report.ExitCode == nil || *report.ExitCode != 0 {
			return raw
		}
		text := "程序已运行。"
		if report.Page != nil {
			text = "已读取网页 " + clipRunes(report.Page.Title, 60) + "。"
			if name == "browser_action" {
				text += report.Notice
			}
		}
		if len(report.Artifacts) > 0 {
			text += "已保存到文件库，共 " + strconv.Itoa(len(report.Artifacts)) + " 个文件。"
		}
		return text
	}
	return raw
}

type approvalCopy struct {
	field, label, reason string
}

var ihtmlApprovalCopy = map[string]approvalCopy{
	"browser_action":         {"url", "访问页面", "将在外部网站执行指定操作。请展开详情核对每一步、填写内容和提交地址，勿提交私人信息或凭据。"},
	"enable_script_tool":     {"id", "脚本编号", "启用后，授权范围内的用户可调用此版本。停用会阻止后续调用。请核对版本、使用范围和测试结果。"},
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
		if strings.Contains(name, "__") {
			return "将把详情中的参数发送到外部服务，可能修改数据或触发操作。请核对工具、目标和参数。", &ihtml.ToolCallPresentation{
				ReasonLabel: "操作影响", ConfirmText: "确认调用", CancelText: "拒绝",
				Facts: []ihtml.ToolCallFact{{Label: "外部工具", Value: clipRunes(textfmt.RedactSecrets(name), 64)}},
			}
		}
		return "请核对操作和参数。拒绝后不会执行本次操作。", nil
	}
	view := &ihtml.ToolCallPresentation{ReasonLabel: "操作影响", ConfirmText: "确认" + ihtmlToolTitle(name), CancelText: "拒绝"}
	var fields map[string]json.RawMessage
	if spec.field != "" && json.Unmarshal(args, &fields) == nil {
		if target := ihtmlApprovalTarget(spec.field, fields[spec.field]); target != "" {
			view.Facts = []ihtml.ToolCallFact{{Label: spec.label, Value: clipRunes(textfmt.RedactSecrets(target), 120)}}
		}
		switch name {
		case "enable_script_tool":
			if version := ihtmlApprovalTarget("version", fields["version"]); version != "" {
				view.Facts = append(view.Facts, ihtml.ToolCallFact{Label: "版本", Value: "v" + version})
			}
			var enabled *bool
			if json.Unmarshal(fields["enabled"], &enabled) == nil && enabled != nil {
				action := "停用"
				if *enabled {
					action = "启用"
				}
				view.Facts = append(view.Facts, ihtml.ToolCallFact{Label: "操作", Value: action})
				view.ConfirmText = "确认" + action
			}
		case "browser_action":
			var post struct{ URL, Body string }
			if json.Unmarshal(fields["submit"], &post) == nil && post.URL != "" {
				view.Facts = append(view.Facts,
					ihtml.ToolCallFact{Label: "提交到", Value: clipRunes(textfmt.RedactSecrets(post.URL), 180)},
					ihtml.ToolCallFact{Label: "提交内容", Value: clipRunes(textfmt.RedactSecrets(post.Body), 180)})
				view.ConfirmText = "确认操作并提交"
			}
		}
	}
	return spec.reason, view
}

func ihtmlApprovalTarget(field string, raw json.RawMessage) string {
	switch field {
	case "id", "project_id", "worker_id", "user_id", "version":
		var id int64
		if json.Unmarshal(raw, &id) == nil && id > 0 {
			return strconv.FormatInt(id, 10)
		}
	case "ids":
		var ids []string
		if json.Unmarshal(raw, &ids) == nil {
			return strings.Join(ids, "、")
		}
	case "name", "revision_id", "key", "url":
		var name string
		if json.Unmarshal(raw, &name) == nil {
			return strings.TrimSpace(name)
		}
	}
	return ""
}
