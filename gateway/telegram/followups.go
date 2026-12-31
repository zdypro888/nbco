package telegram

import (
	"context"
	"fmt"
	"html"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

func (g *Gateway) followupLink() string {
	if base := g.workspaceURL("tasks"); base != "" {
		return `<a href="` + html.EscapeString(base+"&followups=1") + `">打开群聊跟进</a>`
	}
	return "可在工作中心的「群聊跟进」里核对。"
}

// A read-only private shortcut. No LLM call or conversation history.
func (g *Gateway) followupSummary(ctx context.Context, userID int64) string {
	page, err := g.store.TelegramFollowups(ctx, userID, false, 5, 0)
	if err != nil {
		return "暂时无法读取群聊跟进，请稍后重试。"
	}
	if !page.Enabled {
		return "目前没有你负责的群事件监控。开启监控后，这里会列出群里的明确约定和风险。"
	}
	if page.Pending == 0 {
		return "群聊里暂时没有待跟进事项。\n\n" + g.followupLink()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>群聊跟进 · 待处理 %d 项</b>", page.Pending)
	if page.Hints > 0 {
		fmt.Fprintf(&b, "\n其中 %d 条为未确认的线索，可在工作中心批量核对。", page.Hints)
	}
	for _, item := range page.Items {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = item.Content
		}
		label := "约定"
		if item.Hint {
			label = "线索"
		} else if item.Kind == store.WorkEvidenceRisk {
			label = "风险"
		}
		fmt.Fprintf(&b, "\n\n<b>%s</b> · %s · %s\n%s", label,
			html.EscapeString(textfmt.TruncateRunes(item.Group, 40)), item.EventAt.In(g.timeZone()).Format("01-02 15:04"),
			html.EscapeString(textfmt.TruncateRunes(strings.Join(strings.Fields(title), " "), 100)))
		if item.SourceURL != "" {
			fmt.Fprintf(&b, `  <a href="%s">原消息</a>`, html.EscapeString(item.SourceURL))
		}
	}
	if page.Pending > len(page.Items) {
		fmt.Fprintf(&b, "\n\n另有 %d 项待处理。", page.Pending-len(page.Items))
	}
	return b.String() + "\n\n" + g.followupLink()
}
