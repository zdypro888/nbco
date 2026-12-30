package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
)

func teamResults(ctx context.Context, s *store.Store, viewer int64, days, offset int) (string, error) {
	users, err := s.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	start := min(offset, len(users))
	end := min(start+20, len(users))
	var ids []int64
	for _, v := range users[start:end] {
		ids = append(ids, v.ID)
	}
	rows, err := s.WorkResults(ctx, viewer, ids, days)
	if err != nil {
		return "", err
	}
	out := describeWork(rows, days)
	if end < len(users) {
		out += fmt.Sprintf("还有成员，继续查询 offset=%d。", end)
	}
	return out, nil
}

func describeWork(rows []store.WorkResult, days int) string {
	if len(rows) == 0 {
		return "本页没有可见的工作统计。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "近 %d 天，按验收记录归属和任务去重。首次验收只看任务有记录以来的第一次，按时提交只看已通过且截止与最终提交时间齐全的任务。退回和通过可能是同一任务。独立工作机执行按发起人和执行机分别展示，不能相加。\n", days)
	for _, r := range rows {
		kind, action := "员工", "委托"
		if r.Worker {
			kind, action = "工作机", "执行"
		}
		fmt.Fprintf(&b, "#%d %q（%s）通过 %d，退回 %d", r.UserID, textfmt.TruncateRunes(textfmt.RedactSecrets(r.Name), 80), kind, r.Accepted, r.Returned)
		if r.FirstReviewed > 0 {
			fmt.Fprintf(&b, "，首次通过 %d/%d", r.FirstPassed, r.FirstReviewed)
		} else {
			b.WriteString("，无首次验收")
		}
		if r.Timed > 0 {
			fmt.Fprintf(&b, "，按时提交 %d/%d", r.OnTime, r.Timed)
		}
		if r.MissingSubmission > 0 {
			fmt.Fprintf(&b, "，缺提交时间 %d", r.MissingSubmission)
		}
		fmt.Fprintf(&b, "，自行归档 %d，独立%s成功 %d。当前未提交 %d（逾期 %d，待补充 %d），待验收 %d。\n", r.SelfClosed, action, r.IndependentJobs, r.Open, r.Overdue, r.WaitingInput, r.PendingReview)
	}
	return b.String()
}
