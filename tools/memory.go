package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

const historySearchLimit = 8

// memoryTools 情景记忆与成本：search_history 人人可用（只搜自己名下会话）；
// ai_usage_stats 限超管（注册表兜底）。
func memoryTools(d Deps, u *store.User) []ai.Tool {
	return []ai.Tool{
		immediateTool(tool("search_history", "跨会话检索当前用户的历史对话（语义+关键词）。用于回忆用户原话、讨论过程和旧答复；AI 历史文本不是当前事实或动作成功证据，涉及现状时还要查询对应结构化数据。只能搜到当前用户自己的私聊会话。",
			obj(map[string]any{"query": p("string", "要找的话题（自然语言）")}, "query"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					Query string `json:"query"`
				}
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				q := strings.TrimSpace(args.Query)
				if q == "" {
					return "查询不能为空。", nil
				}
				var ms []store.ChatMessage
				var err error
				if d.Knowledge != nil {
					ms, err = d.Knowledge.SearchHistory(ctx, u.ID, q, historySearchLimit)
				} else {
					ms, err = d.Store.SearchMessagesOfUser(ctx, u.ID, q, historySearchLimit)
				}
				if err != nil {
					return "", err
				}
				if len(ms) == 0 {
					return "（历史对话里没有找到相关内容）", nil
				}
				var b strings.Builder
				b.WriteString("历史对话片段（按相关度；AI 文本仅是旧答复，不证明当前状态）：\n")
				for _, m := range ms {
					who := "用户"
					content := m.Content
					if m.Role == string(ai.RoleAssistant) {
						who = "AI"
						content = textfmt.StripHistoryMetadata(content)
					}
					fmt.Fprintf(&b, "- [%s·%s] %s\n", fmtTime(m.EventAt(), d.TZ), who, truncate(content, 300))
				}
				return b.String(), nil
			})),

		tool("ai_usage_stats", "查看业务时区今天、近7天和30天的调用和 token 统计，按通道、用途和回退原因区分，含按人排行和战略目标执行成本。"+
			"注意：目标维度只反映 AI 员工执行成本（worker 调用模型），不含对话/催办/周报等系统轮次，也未归因的目标为空——评估目标 ROI 时以 worker 执行成本为准。",
			obj(nil),
			func(ctx context.Context, _ json.RawMessage) (string, error) {
				return usageReport(ctx, d, time.Now())
			}),
	}
}

func usageDayStart(now time.Time, zone *time.Location) time.Time {
	if zone == nil {
		zone = time.UTC
	}
	year, month, day := now.In(zone).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, zone)
}

func usageReport(ctx context.Context, d Deps, now time.Time) (string, error) {
	today := usageDayStart(now, d.TZ)
	now = now.In(today.Location())
	var b strings.Builder
	fmt.Fprintf(&b, "业务时区 %s，按引擎调用记录汇总。历史合计保留为未归因，金额以供应商账单为准。\n", today.Location())
	for _, r := range []struct {
		label string
		since time.Time
	}{
		{"今天", today}, {"近7天", now.AddDate(0, 0, -7)}, {"近30天", now.AddDate(0, 0, -30)},
	} {
		groups, err := d.Store.AIUsageByRouteSince(ctx, r.since)
		if err != nil {
			return "", err
		}
		var t store.AIUsageTotal
		for _, g := range groups {
			t.Calls += g.Calls
			t.InputTokens += g.InputTokens
			t.OutputTokens += g.OutputTokens
		}
		fmt.Fprintf(&b, "%s：%d 次调用，输入 %d / 输出 %d tokens\n", r.label, t.Calls, t.InputTokens, t.OutputTokens)
		for _, g := range groups {
			fmt.Fprintf(&b, "- %s：%d 次，输入 %d / 输出 %d", usageRouteLabel(g), g.Calls, g.InputTokens, g.OutputTokens)
			if g.MissingTokens > 0 {
				fmt.Fprintf(&b, "（%d 次未上报 token）", g.MissingTokens)
			}
			b.WriteByte('\n')
		}
	}
	rows, err := d.Store.AIUsageByUserSince(ctx, now.AddDate(0, 0, -7))
	if err != nil {
		return "", err
	}
	if len(rows) > 0 {
		b.WriteString("\n近7天按人（含 AI 员工）：\n")
		for _, r := range rows {
			fmt.Fprintf(&b, "- %s：%d 次，输入 %d / 输出 %d\n", r.Name, r.Calls, r.InputTokens, r.OutputTokens)
		}
	}
	goals, err := d.Store.AIUsageByGoalSince(ctx, now.AddDate(0, 0, -30))
	if err != nil {
		return "", err
	}
	if len(goals) > 0 {
		b.WriteString("\n近30天按战略目标（仅 worker 执行成本）：\n")
		for _, g := range goals {
			fmt.Fprintf(&b, "- %s（%s）：%d 次，输入 %d / 输出 %d\n", g.Title, internalRef("目标", g.GoalID), g.Calls, g.InputTokens, g.OutputTokens)
		}
	}
	return b.String(), nil
}

func usageRouteLabel(g store.AIUsageByRoute) string {
	route := map[string]string{"codex": "Codex", "api": "API"}[g.Route]
	if route == "" {
		return "未归因"
	}
	phase := map[string]string{"main": "主调用", "resume": "审批续跑", "repair": "答复整理", "background": "后台调用"}[g.Phase]
	if g.Phase == "background" {
		if name := map[string]string{"memory_miner": "记忆提取", "worker_llm": "工作机", "automation_assessment": "自动化核验", "compact": "上下文压缩"}[g.Kind]; name != "" {
			phase = name
		} else if g.Kind != "" {
			phase += " · " + g.Kind
		}
	}
	reason := map[string]string{"quota": "额度预检已满", "quota_retry": "额度复核已满", "model_override": "临时模型", "output_limit": "输出上限", "empty_reply": "缺少正文", "agent_error": "执行中断"}[g.Reason]
	if phase != "" {
		route += " · " + phase
	}
	if reason != "" {
		route += " · " + reason
	}
	return route
}
