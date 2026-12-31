package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const followupChat int64 = -1001234567890

func followupFixture(t *testing.T, s *Store, u *User) WorkEvidenceInput {
	t.Helper()
	ctx := context.Background()
	if err := s.SaveTelegramGroupState(ctx, TelegramGroupState{ChatID: followupChat, Status: "member", Title: "设计组"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTelegramGroupMonitor(ctx, TelegramGroupMonitor{ChatID: followupChat, Enabled: true, NotifyUserID: u.ID, CreatedBy: u.ID}); err != nil {
		t.Fatal(err)
	}
	session, err := s.StartGroupSession(ctx, u.ID, fmt.Sprintf("telegram:group:%d", followupChat), "eino")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.AppendMessageWithEnvelope(ctx, session.ID, "user", "这是不能复制给任务参与者的消息", MessageEnvelope{Provider: "telegram", ExternalChatRef: fmt.Sprint(followupChat), ExternalMessageRef: "72"})
	if err != nil {
		t.Fatal(err)
	}
	return WorkEvidenceInput{SourceType: WorkEvidenceSourceTelegramGroupAnalysis, SourceKey: "tg-risk", Kind: WorkEvidenceRisk, Status: WorkEvidenceObserved, Title: "待确认", Content: "等最终确认", SourceMessageID: &m, Confidence: 0.85, EventAt: time.Now(), Metadata: json.RawMessage(`{"telegram_chat_id":-1001234567890}`), CreatedBy: &u.ID}
}

func TestTelegramFollowupsArePrivateTraceableAndReplaySafe(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	admin := mkUser(t, s, "root", true)
	recipient := mkUser(t, s, "recipient", false)
	in := followupFixture(t, s, recipient)
	target := fmt.Sprintf("telegram:group:%d", followupChat)
	grant := Grant{Kind: KindActive, UserID: recipient.ID, Action: "manage_telegram_group", Target: target, GrantedBy: admin.ID}
	if err := s.GrantPerm(ctx, grant); err != nil {
		t.Fatal(err)
	}
	write := func(in WorkEvidenceInput) int64 {
		t.Helper()
		e, err := s.UpsertWorkEvidence(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	first := write(in)
	for i, example := range []struct {
		kind, flag string
		age        int
	}{
		{WorkEvidenceRisk, "", 31}, {WorkEvidenceRisk, `,"follow_up":false`, 0},
		{WorkEvidenceUpdate, "", 0}, {WorkEvidenceDecision, "", 0}, {WorkEvidenceUpdate, `,"follow_up":true`, 33},
	} {
		row := in
		row.SourceKey = fmt.Sprint(i)
		row.Kind = example.kind
		row.Metadata = json.RawMessage(`{"telegram_chat_id":-1001234567890` + example.flag + `}`)
		row.EventAt = row.EventAt.AddDate(0, 0, -example.age)
		write(row)
	}
	list := func(uid int64, done bool, offset int) TelegramFollowupPage {
		t.Helper()
		page, err := s.TelegramFollowups(ctx, uid, done, 1, offset)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	hidden := func(uid int64) {
		t.Helper()
		if p := list(uid, false, 0); p.Pending+p.Handled > 0 || len(p.Items) != 0 {
			t.Fatalf("other user can see %+v", p)
		}
		if err := s.ReviewTelegramFollowup(ctx, uid, first, TelegramFollowupReview{Action: "ignore"}); !errors.Is(err, ErrFollowupUnavailable) {
			t.Fatalf("unauthorized mutation %v", err)
		}
	}
	hidden(admin.ID)
	p := list(recipient.ID, false, 0)
	if !p.Enabled || p.Pending != 2 || p.Handled != 0 || len(p.Items) != 1 || p.Items[0].ID != first || p.Items[0].Group != "设计组" || p.Items[0].SourceURL != "https://t.me/c/1234567890/72" {
		t.Fatalf("%+v", p)
	}
	if next := list(recipient.ID, false, 1); len(next.Items) != 1 || next.Items[0].Kind != WorkEvidenceUpdate {
		t.Fatalf("page %+v", next)
	}
	if empty := list(recipient.ID, false, 2); len(empty.Items) != 0 || empty.Pending != 2 {
		t.Fatalf("empty page %+v", empty)
	}
	if err := s.ReviewTelegramFollowup(ctx, recipient.ID, first, TelegramFollowupReview{Action: "ignore"}); err != nil {
		t.Fatal(err)
	}
	write(in)
	p = list(recipient.ID, true, 0)
	if p.Pending != 1 || p.Handled != 1 || len(p.Items) != 1 || p.Items[0].ReviewID == nil || p.Items[0].Outcome != "ignore" {
		t.Fatalf("replay %+v", p)
	}
	review := *p.Items[0].ReviewID
	if err := s.ReviewTelegramFollowup(ctx, recipient.ID, first, TelegramFollowupReview{Action: "restore", ReviewID: review}); err != nil {
		t.Fatal(err)
	}
	project := mkProject(t, s, admin.ID)
	private := mkTask(t, s, project.ID, admin.ID, admin.ID, "不可见任务", nil)
	if err := s.ReviewTelegramFollowup(ctx, recipient.ID, first, TelegramFollowupReview{Action: "link", TaskID: private.ID}); !errors.Is(err, ErrFollowupUnavailable) {
		t.Fatalf("linked private task %v", err)
	}
	shared := mkTask(t, s, project.ID, admin.ID, recipient.ID, "更新周报", nil)
	if err := s.ReviewTelegramFollowup(ctx, recipient.ID, first, TelegramFollowupReview{Action: "link", TaskID: shared.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewTelegramFollowup(ctx, recipient.ID, first, TelegramFollowupReview{Action: "restore", ReviewID: review}); !errors.Is(err, ErrFollowupUnavailable) {
		t.Fatalf("stale undo %v", err)
	}
	if _, err := s.UpdateTaskStatus(ctx, shared.ID, "in_progress"); err != nil {
		t.Fatal(err)
	}
	p = list(recipient.ID, true, 0)
	if len(p.Items) != 1 || p.Items[0].Outcome != "link" || p.Items[0].TaskStatus != "in_progress" || p.Items[0].Assignee != recipient.Name {
		t.Fatalf("link %+v", p)
	}
	var untouched bool
	if err := s.pool.QueryRow(ctx, "SELECT task_id IS NULL AND project_id IS NULL AND status='observed' FROM work_evidence WHERE id=$1", first).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("mutated evidence %t %v", untouched, err)
	}
	if err := s.RevokePerm(ctx, admin.ID, grant.Kind, recipient.ID, grant.Action, grant.Target); err != nil {
		t.Fatal(err)
	}
	hidden(recipient.ID)
	if err := s.GrantPerm(ctx, grant); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTelegramGroupMonitor(ctx, TelegramGroupMonitor{ChatID: followupChat, Enabled: true, NotifyUserID: admin.ID}); err != nil {
		t.Fatal(err)
	}
	hidden(admin.ID)
	hidden(recipient.ID)
}

func TestTelegramFollowupTaskAtomicity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	u := mkUser(t, s, "monitor", true)
	project := mkProject(t, s, u.ID)
	in := followupFixture(t, s, u)
	e, err := s.UpsertWorkEvidence(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindTelegramGroupProject(ctx, followupChat, project.ID, u.ID, ""); err != nil {
		t.Fatal(err)
	}
	wrong, err := s.CreateProject(ctx, "其他项目", "", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string, pid, assignee int64) error {
		_, err := s.CreateTaskFromFollowup(ctx, &Task{ProjectID: pid, AssignerID: u.ID, AssigneeID: assignee, Title: name}, nil, u.ID, e.ID)
		return err
	}
	if err := create("错误项目", wrong.ID, u.ID); !errors.Is(err, ErrFollowupUnavailable) {
		t.Fatalf("cross-project %v", err)
	}
	if err := create("不存在的成员", project.ID, 99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid %v", err)
	}
	if p, err := s.TelegramFollowups(ctx, u.ID, false, 10, 0); err != nil || p.Pending != 1 || p.Handled != 0 {
		t.Fatalf("failed task left receipt %+v %v", p, err)
	}
	var group sync.WaitGroup
	results := make(chan error, 8)
	for i := range cap(results) {
		group.Go(func() { results <- create(fmt.Sprintf("修改稿 %d", i), project.ID, u.ID) })
	}
	group.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else if !errors.Is(err, ErrFollowupUnavailable) {
			t.Fatal(err)
		}
	}
	var tasks int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM tasks").Scan(&tasks); err != nil || tasks != 1 || success != 1 {
		t.Fatalf("tasks=%d successes=%d err=%v", tasks, success, err)
	}
	p, err := s.TelegramFollowups(ctx, u.ID, true, 10, 0)
	if err != nil || p.Pending != 0 || p.Handled != 1 || len(p.Items) != 1 || p.Items[0].TaskID == nil {
		t.Fatalf("linked task %+v %v", p, err)
	}
	in.SourceKey = "tg-risk-next"
	next, err := s.UpsertWorkEvidence(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	e = next
	if err := create(p.Items[0].TaskTitle, project.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	p, err = s.TelegramFollowups(ctx, u.ID, true, 10, 0)
	if err != nil || p.Handled != 2 || len(p.Items) != 2 || *p.Items[0].TaskID != *p.Items[1].TaskID {
		t.Fatalf("merge %+v %v", p, err)
	}
}

func TestTelegramFollowupTaskHintsRequireOneVisibleSourceReference(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	admin := mkUser(t, s, "admin", true)
	user := mkUser(t, s, "owner", false)
	if err := s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: user.ID, GrantedBy: admin.ID, Action: "manage_telegram_group", Target: TargetAll}); err != nil {
		t.Fatal(err)
	}
	in := followupFixture(t, s, user)
	p := mkProject(t, s, user.ID)
	visible := mkTask(t, s, p.ID, admin.ID, user.ID, "确认排期", nil)
	hidden := mkTask(t, s, p.ID, admin.ID, admin.ID, "限制访问", nil)
	in.Content = fmt.Sprintf("模型补了 #%d", visible.ID)
	e, err := s.UpsertWorkEvidence(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	check := func(message string, want bool) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, "UPDATE chat_messages SET content=$2 WHERE id=$1", *in.SourceMessageID, message); err != nil {
			t.Fatal(err)
		}
		page, err := s.TelegramFollowups(ctx, user.ID, false, 3, 0)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("list %v %+v", err, page)
		}
		f := page.Items[0]
		if f.TaskID != nil || f.ReviewID != nil || (f.SuggestedID != nil) != want || want && (*f.SuggestedID != visible.ID || f.SuggestedTitle != visible.Title) || !want && f.SuggestedTitle != "" {
			t.Fatalf("message %q: %+v", message, f)
		}
	}
	check("没有任务编号", false)
	check(fmt.Sprintf("任务内部编号 %d，仍在等", visible.ID), true)
	check(fmt.Sprintf("请看任务 #%d 和 #%d", visible.ID, hidden.ID), false)
	check(fmt.Sprintf("这条是 #%d", hidden.ID), false)
	check("#9999999999999999999999", false)
	check(fmt.Sprintf("待确认 ＃%d，还是 #%d", visible.ID, visible.ID), true)
	if err := s.ReviewTelegramFollowup(ctx, user.ID, e.ID, TelegramFollowupReview{Action: "handled"}); err != nil {
		t.Fatal(err)
	}
	done, err := s.TelegramFollowups(ctx, user.ID, true, 3, 0)
	if err != nil || len(done.Items) != 1 || done.Items[0].SuggestedID != nil {
		t.Fatalf("stale hint %+v %v", done, err)
	}
}

func TestTelegramFollowupsRecheckGroupAndLinkedTaskAccess(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	admin, reviewer := mkUser(t, s, "admin", true), mkUser(t, s, "reviewer", false)
	if err := s.GrantPerm(ctx, Grant{Kind: KindActive, UserID: reviewer.ID, Action: "manage_telegram_group", Target: TargetAll, GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	in := followupFixture(t, s, reviewer)
	p := mkProject(t, s, admin.ID)
	task := mkTask(t, s, p.ID, admin.ID, admin.ID, "仅对参与人可见", nil)
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, admin.ID, []TaskParticipantInput{{UserID: reviewer.ID, Role: TaskParticipantWatcher}}); err != nil {
		t.Fatal(err)
	}
	e, err := s.UpsertWorkEvidence(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewTelegramFollowup(ctx, reviewer.ID, e.ID, TelegramFollowupReview{Action: "link", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceTaskParticipants(ctx, task.ID, admin.ID, nil); err != nil {
		t.Fatal(err)
	}
	page, err := s.TelegramFollowups(ctx, reviewer.ID, true, 4, 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("page %+v err %v", page, err)
	}
	item := page.Items[0]
	if item.Outcome != "link" || item.TaskID != nil || item.TaskTitle != "" || item.TaskStatus != "" || item.Assignee != "" || item.Deadline != nil || item.SuggestedID != nil {
		t.Fatalf("task access was revoked: %+v", item)
	}
	checkHidden := func() {
		t.Helper()
		if p, err := s.TelegramFollowups(ctx, reviewer.ID, true, 4, 0); err != nil || p.Enabled || p.Handled != 0 || len(p.Items) != 0 {
			t.Fatalf("hidden: %+v %v", p, err)
		}
		if err := s.ReviewTelegramFollowup(ctx, reviewer.ID, e.ID, TelegramFollowupReview{Action: "restore", ReviewID: *item.ReviewID}); !errors.Is(err, ErrFollowupUnavailable) {
			t.Fatalf("stale decision %v", err)
		}
	}
	if err := s.SaveTelegramGroupMonitor(ctx, TelegramGroupMonitor{ChatID: followupChat, Enabled: false, NotifyUserID: reviewer.ID}); err != nil {
		t.Fatal(err)
	}
	checkHidden()
	if err := s.SaveTelegramGroupMonitor(ctx, TelegramGroupMonitor{ChatID: followupChat, Enabled: true, NotifyUserID: reviewer.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTelegramGroupState(ctx, TelegramGroupState{ChatID: followupChat, Status: "left"}); err != nil {
		t.Fatal(err)
	}
	checkHidden()
}

func TestTelegramFollowupBatchRechecksProjectScopeAndSerializesClaims(t *testing.T) {
	s, ctx := openTestStore(t), t.Context()
	u := mkUser(t, s, "Lead", true)
	p := mkProject(t, s, u.ID)
	in := followupFixture(t, s, u)
	for i := range 3 {
		in.SourceKey = fmt.Sprint(i)
		if _, err := s.UpsertWorkEvidence(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	selectAll := func() []FollowupRef {
		page, err := s.TelegramFollowups(ctx, u.ID, false, 5, 0)
		if err != nil || len(page.Items) != 3 {
			t.Fatal(page, err)
		}
		var refs []FollowupRef
		for _, item := range page.Items {
			refs = append(refs, FollowupRef{item.ID, item.Version})
		}
		return refs
	}
	task := mkTask(t, s, p.ID, u.ID, u.ID, "装置测试", nil)
	batch := FollowupBatch{TelegramFollowupReview: TelegramFollowupReview{Action: "link", TaskID: task.ID}, Items: selectAll()}
	if err := s.BindTelegramGroupProject(ctx, followupChat, p.ID, u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewFollowupBatch(ctx, u.ID, batch); !errors.Is(err, ErrFollowupUnavailable) {
		t.Fatalf("stale binding: %v", err)
	}
	batch.Items = selectAll()
	other, err := s.CreateProject(ctx, "另一项目", "", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	wrong := batch
	wrong.TaskID = mkTask(t, s, other.ID, u.ID, u.ID, "无关", nil).ID
	if err := s.ReviewFollowupBatch(ctx, u.ID, wrong); !errors.Is(err, ErrFollowupUnavailable) {
		t.Fatalf("incompatible link: %v", err)
	}
	opposite := FollowupBatch{TelegramFollowupReview: TelegramFollowupReview{Action: "ignore"}, Items: []FollowupRef{batch.Items[2], batch.Items[1], batch.Items[0]}}
	results := make(chan error, 2)
	for _, b := range []FollowupBatch{batch, opposite} {
		go func() { results <- s.ReviewFollowupBatch(ctx, u.ID, b) }()
	}
	ok, conflict := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			ok++
		case errors.Is(err, ErrFollowupUnavailable):
			conflict++
		default:
			t.Fatal(err)
		}
	}
	page, err := s.TelegramFollowups(ctx, u.ID, true, 5, 0)
	if err != nil || page.Handled != 3 || page.Pending != 0 || ok != 1 || conflict != 1 || len(page.Items) != 3 {
		t.Fatal(page, err, ok, conflict)
	}
	for _, item := range page.Items {
		if item.Outcome != page.Items[0].Outcome || item.Outcome == "link" && (item.TaskID == nil || *item.TaskID != task.ID) {
			t.Fatal(page)
		}
	}
}
