package telegram

import (
	"context"
	"fmt"
	"html"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

func (g *Gateway) todaySummary(ctx context.Context, user int64) string {
	w, err := g.store.Today(ctx, user, 10, 0, false)
	if err != nil {
		return "暂时无法读取个人待办，请稍后再试。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>我的待办 · %d 项</b>", w.Total)
	if w.Later > 0 {
		fmt.Fprintf(&b, " · 稍后 %d 项", w.Later)
	}
	if w.Total == 0 {
		b.WriteString("\n目前没有需要处理的事项。")
	}
	for _, i := range w.Items {
		title := html.EscapeString(textfmt.TruncateRunes(strings.Join(strings.Fields(i.Title), " "), 70))
		fmt.Fprintf(&b, "\n\n<b>%s</b> · %s", html.EscapeString(i.Action), title)
		link := ""
		if i.Kind == "task" && i.Status == store.TaskDone {
			if i.SubmittedAt != nil {
				fmt.Fprintf(&b, " · %s 提交", i.SubmittedAt.In(g.timeZone()).Format("2006-01-02"))
			}
		} else if i.Deadline != nil {
			fmt.Fprintf(&b, " · %s", i.Deadline.In(g.timeZone()).Format("01-02 15:04"))
		}
		switch i.Kind {
		case "custom":
			if base := g.workspaceURL("command"); base != "" {
				link = fmt.Sprintf("%s&item=%d", base, i.ID)
			}
		case "task":
			if base := g.workspaceURL("tasks"); base != "" {
				link = fmt.Sprintf("%s&task=%d", base, i.ID)
			}
		case "expense":
			if base := g.workspaceURL("expenses"); base != "" {
				link = fmt.Sprintf("%s&month=%s&expense=%d", base, i.Month, i.ID)
				if i.Team {
					link += "&scope=team"
				}
			}
		case "followup":
			if base := g.workspaceURL("tasks"); base != "" {
				link = fmt.Sprintf("%s&followups=1&focus=%d", base, i.ID)
			}
		case "material":
			if base := g.workspaceURL("command"); base != "" {
				link = fmt.Sprintf("%s&material=%d", base, i.ID)
			}
		}
		if link != "" {
			fmt.Fprintf(&b, `  <a href="%s">处理</a>`, html.EscapeString(link))
		}
	}
	if w.FollowupHints > 0 {
		fmt.Fprintf(&b, "\n\n另有 %d 条群聊线索，未列入待办。%s", w.FollowupHints, g.followupLink())
	}
	if base := g.workspaceURL("command"); base != "" {
		fmt.Fprintf(&b, `

<a href="%s">查看全部待办</a>`, html.EscapeString(base))
	}
	return b.String()
}
