package sched

import (
	"fmt"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

func renderTaskWaits(r *store.WaitReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "需要推进的等待 · %d 项", r.Total)
	for _, item := range r.Items {
		age := "起点未知"
		if item.Seconds != nil {
			n := *item.Seconds
			switch {
			case n >= 3600:
				age = fmt.Sprintf("已等 %d 小时 %d 分", n/3600, n%3600/60)
			case n >= 60:
				age = fmt.Sprintf("已等 %d 分钟", n/60)
			default:
				age = "刚开始等待"
			}
		}
		title := textfmt.TruncateRunes(strings.Join(strings.Fields(item.Title), " "), 42)
		action := textfmt.TruncateRunes(strings.Join(strings.Fields(item.NextAction()), " "), 45)
		fmt.Fprintf(&b, "\n- #%d %s · %s · ", item.ID, title, age)
		if item.Stage == "dependency" && len(item.Upstream) > 0 {
			fmt.Fprintf(&b, "先处理 #%d · ", item.Upstream[0].ID)
		}
		b.WriteString(action)
		if item.Affected > 0 {
			fmt.Fprintf(&b, " · 影响 %d 项", item.Affected)
		}
	}
	return b.String()
}
