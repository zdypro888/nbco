package sched

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// A maintenance job owns business facts and rendering. The scheduler owns
// membership, leases and the single notification boundary. A batch has no
// notification options or channel: it can only persist an internal outcome.
type maintenanceJob struct {
	key, label, itemKind, itemLabel string
	firstDay, batchSize             int
	companyWide                     bool
	load                            func(context.Context, int64) ([]int64, error)
	batchKey                        func(string, int, []int64) string
	prepare                         func(context.Context, *store.User, []int64, int) (string, []store.AutomationItem, error)
	allowedTools                    []string
	verifyWrite                     func(int64, chat.AutomationExecution) (string, string, string)
	report                          func(context.Context, string, []maintenanceBatch) (maintenanceReport, error)
}

type maintenanceCycle struct {
	maintenanceJob
	admin   *store.User
	scope   int64 // zero for company-wide work, otherwise the owner of the facts
	month   string
	expires time.Time
}

type maintenanceBatch struct {
	ids []int64
	run *store.AutomationRun
}

type maintenanceReport struct {
	body        string
	changed     int
	unconfirmed []int64
}

func (s *Scheduler) monthlyMaintenance(ctx context.Context, now time.Time, job maintenanceJob) {
	if s.orch == nil || s.dailyHour < 0 {
		return
	}
	local := now.In(s.tz)
	due, expires := monthlyAutomationWindow(local, s.dailyHour, job.firstDay)
	if !due {
		return
	}
	// This is just a fast path. ClaimMaintenanceRun checks the live lease
	// again inside the serialized transaction shared by all replicas.
	if active, err := s.store.HasActiveAutomationRun(ctx, job.key, time.Now().UTC()); err != nil {
		slog.Warn("读取维护任务租约失败", "job", job.key, "err", err)
		return
	} else if active {
		return
	}
	admins, err := s.store.ActiveHumanAdmins(ctx)
	if err != nil {
		slog.Warn("读取维护任务管理员失败", "job", job.key, "err", err)
		return
	}
	for _, admin := range admins {
		cycle := maintenanceCycle{maintenanceJob: job, admin: admin, scope: admin.ID, month: local.Format("2006-01"), expires: expires}
		if job.companyWide {
			cycle.scope = 0
		}
		scheduled, err := s.advanceMaintenance(ctx, cycle)
		if err != nil {
			slog.Warn("推进周期维护失败", "job", job.key, "scope", cycle.scope, "err", err)
		}
		if scheduled || job.companyWide {
			return
		}
	}
}

// advanceMaintenance schedules at most one step. Missing, leased and
// backed-off runs are never counted as finished. Capacity is reserved before
// the durable claim, so a busy pool cannot spend an attempt.
func (s *Scheduler) advanceMaintenance(ctx context.Context, c maintenanceCycle) (bool, error) {
	summaryKey := c.month + ":summary"
	summary, err := s.store.AutomationCycleSummary(ctx, c.key, summaryKey, c.scope)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if summary.Terminal() || summary != nil && summary.AvailableAt.After(time.Now()) {
		return false, nil
	}
	summaryScope := c.scope
	if summary != nil {
		summaryScope = summary.SubjectID
		if summary.ResultText != "" {
			// Resume only delivery of the frozen report, even if source data
			// is unavailable or has since changed.
			return s.queueMaintenanceSummary(ctx, c, summaryKey, summaryScope, nil), nil
		}
	}
	snapshot, err := s.store.AutomationSnapshotByKey(ctx, c.key, c.month, c.scope)
	if errors.Is(err, store.ErrNotFound) {
		ids, loadErr := c.load(ctx, c.scope)
		if loadErr != nil {
			return false, loadErr
		}
		snapshot, err = s.store.GetOrCreateAutomationSnapshot(ctx, c.key, c.month, c.scope, c.itemKind, ids, c.expires)
	}
	if err != nil {
		return false, err
	}
	if snapshot.ItemKind != c.itemKind || c.batchSize < 1 {
		return false, errors.New("维护任务快照或批次配置不匹配")
	}
	if len(snapshot.ItemIDs) == 0 {
		return s.queueMaintenanceSummary(ctx, c, summaryKey, summaryScope, nil), nil
	}
	batches := make([]maintenanceBatch, 0, (len(snapshot.ItemIDs)+c.batchSize-1)/c.batchSize)
	keys := make([]string, 0, cap(batches))
	seen := map[string]bool{summaryKey: true, "": true}
	for ids := range slices.Chunk(snapshot.ItemIDs, c.batchSize) {
		key := c.batchKey(c.month, len(keys)+1, ids)
		if seen[key] {
			return false, errors.New("维护批次标识为空或重复")
		}
		seen[key] = true
		keys = append(keys, key)
		batches = append(batches, maintenanceBatch{ids: ids})
	}
	runs, err := s.store.AutomationRunsByKeys(ctx, c.key, c.scope, keys)
	if err != nil {
		return false, err
	}
	settled := true
	for i, key := range keys {
		previous := runs[key]
		if previous.Terminal() {
			batches[i].run = previous
			continue
		}
		settled = false
		if previous != nil && previous.AvailableAt.After(time.Now()) {
			continue
		}
		return s.aiPool.trySubmit(ctx, func() {
			run := s.claimMaintenance(ctx, c, key, c.scope)
			if run != nil {
				remaining := len(snapshot.ItemIDs) - i*c.batchSize - len(batches[i].ids)
				s.executeMaintenanceBatch(ctx, c, run, batches[i].ids, remaining)
			}
		}), nil
	}
	if !settled {
		return false, nil
	}
	return s.queueMaintenanceSummary(ctx, c, summaryKey, summaryScope, batches), nil
}

func (s *Scheduler) claimMaintenance(ctx context.Context, c maintenanceCycle, occurrence string, scope int64) *store.AutomationRun {
	run, err := s.store.ClaimMaintenanceRun(ctx, c.key, occurrence, scope, time.Now().UTC(), c.expires)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Warn("认领周期维护失败", "job", c.key, "occurrence", occurrence, "scope", scope, "err", err)
	}
	return run
}

func (s *Scheduler) executeMaintenanceBatch(ctx context.Context, c maintenanceCycle, run *store.AutomationRun, ids []int64, remaining int) {
	if run.ResultText != "" {
		s.completeAutomation(ctx, run)
		return
	}
	if run.ActionStarted {
		// Even preparing a batch can have effects (e.g. scoring candidates).
		// Never run preparation or the original write turn during recovery.
		s.recoverMaintenance(ctx, c, run, ids, nil)
		return
	}
	// In a normal chat an empty allowlist leaves the full toolset enabled.
	// A background job must explicitly narrow it before even preparing work.
	if len(c.allowedTools) == 0 {
		s.finishMaintenanceBatch(ctx, run, "维护工具范围未配置。", store.AutomationOutcomeFailed, "缺少工具白名单")
		return
	}
	directive, items, err := c.prepare(ctx, c.admin, ids, remaining)
	if err != nil {
		s.retryAutomation(ctx, run, "构建"+c.label+"事实失败: "+err.Error())
		return
	}
	if len(items) == 0 {
		s.finishMaintenanceBatch(ctx, run, "本批次无需处理。", store.AutomationOutcomeNoChange, "")
		return
	}
	targets := make([]int64, len(items))
	for i, item := range items {
		targets[i] = item.ID
	}
	if strings.TrimSpace(directive) == "" || slices.ContainsFunc(targets, func(id int64) bool { return !slices.Contains(ids, id) }) {
		s.finishMaintenanceBatch(ctx, run, "维护输入范围无效。", store.AutomationOutcomeFailed, "指令为空或目标超出本批快照")
		return
	}
	if err := s.store.BeginAutomationAction(ctx, run); err != nil {
		s.retryAutomation(ctx, run, "保存自动化动作边界失败: "+err.Error())
		return
	}
	run.ActionStarted = true
	turnCtx := tools.WithMaintenanceTargets(tools.WithResultData(ctx), targets)
	turn, err := s.runAutomationTurn(turnCtx, c.admin, automationExecutionKey(run), directive, c.label, chat.AutomationTurnOptions{
		TrustedInputEvidence: true, ClosedContext: true, AllowedTools: c.allowedTools, MaxIterations: automationMaxIterations,
	})
	if err != nil {
		s.recoverMaintenance(ctx, c, run, targets, err)
		return
	}
	s.handleCompletedAutomationAction(ctx, run, c, directive, items, turn)
}

func (s *Scheduler) recoverMaintenance(ctx context.Context, c maintenanceCycle, run *store.AutomationRun, ids []int64, interrupted error) {
	objective := fmt.Sprintf("%s，核对范围为 %s ID %v。", c.label, c.itemKind, ids)
	reply, err := s.runAIReplyWithOptions(ctx, c.admin, automationExecutionKey(run), automationRecoveryDirective(objective), c.label+"恢复核对", automationRecoveryOptions())
	cause := c.label + "在中断前可能已执行部分操作"
	if interrupted != nil {
		cause += ": " + interrupted.Error()
	}
	if err != nil || strings.TrimSpace(reply) == "" {
		reply = c.label + "执行状态不确定，系统没有重放操作。"
		if err != nil {
			cause += "；状态核对失败: " + err.Error()
		}
	}
	s.finishMaintenanceBatch(ctx, run, reply, store.AutomationOutcomeUncertain, cause)
}

func (s *Scheduler) finishMaintenanceBatch(ctx context.Context, run *store.AutomationRun, result, outcome, cause string, items ...store.AutomationItem) {
	if err := s.prepareAutomationResult(ctx, run, result, outcome, cause, items...); err != nil {
		s.retryAutomation(ctx, run, "保存维护批次结果失败: "+err.Error())
		return
	}
	s.completeAutomation(ctx, run)
}

// Only a cycle report can reach the notification transport. A quiet report
// closes the same occurrence without allocating a delivery receipt.
func (s *Scheduler) queueMaintenanceSummary(ctx context.Context, c maintenanceCycle, key string, scope int64, batches []maintenanceBatch) bool {
	return s.sendPool.trySubmit(ctx, func() {
		run := s.claimMaintenance(ctx, c, key, scope)
		if run == nil {
			return
		}
		if run.ResultText == "" {
			if err := s.prepareMaintenanceSummary(ctx, c, run, batches); err != nil {
				s.retryAutomation(ctx, run, err.Error())
				return
			}
		}
		if run.Outcome == store.AutomationOutcomeNoChange {
			s.completeAutomation(ctx, run)
			return
		}
		s.deliverPreparedAutomation(ctx, run, c.admin.ID, run.ResultText, c.label+"汇总")
	})
}

func (s *Scheduler) prepareMaintenanceSummary(ctx context.Context, c maintenanceCycle, run *store.AutomationRun, batches []maintenanceBatch) error {
	// Keep the transport boundary across upgrades from per-batch delivery.
	keys := make([]string, len(batches))
	for i, b := range batches {
		keys[i] = "scheduler:" + automationExecutionKey(b.run)
	}
	started, err := s.store.StartedNotificationKeys(ctx, c.scope, keys)
	if err != nil {
		return err
	}
	fresh := make([]maintenanceBatch, 0, len(batches))
	for i, b := range batches {
		if !started[keys[i]] {
			fresh = append(fresh, b)
		}
	}
	report, err := c.report(ctx, c.month, fresh)
	if err != nil {
		return err
	}
	outcome, review := report.finalize(c.itemLabel, fresh)
	if err := s.prepareAutomationResult(ctx, run, report.body, outcome, ""); err != nil {
		return err
	}
	slog.Info("周期维护汇总已记录", "job", c.key, "month", c.month, "batches", len(batches), "previously_attempted", len(started),
		"changed", report.changed, "review", review, "notify", outcome != store.AutomationOutcomeNoChange)
	return nil
}

// A renderer supplies confirmed business changes. Failed, interrupted or
// unverifiable work always needs review, even when the change count is zero.
func (r *maintenanceReport) finalize(itemLabel string, batches []maintenanceBatch) (string, int) {
	var incomplete []int64
	for _, b := range batches {
		switch {
		case b.run.Outcome == store.AutomationOutcomeUncertain:
			r.unconfirmed = append(r.unconfirmed, b.ids...)
		case b.run.Status != "done" || b.run.Outcome != store.AutomationOutcomeSucceeded && b.run.Outcome != store.AutomationOutcomeNoChange:
			incomplete = append(incomplete, b.ids...)
		}
	}
	if len(r.unconfirmed) > 0 {
		r.body += "\n部分结果未确认，请核对以下范围。\n" + maintenanceScope(itemLabel, r.unconfirmed)
	}
	if len(incomplete) > 0 {
		r.body += "\n以下范围的处理未完成。\n" + maintenanceScope(itemLabel, incomplete)
	}
	review := len(r.unconfirmed) + len(incomplete)
	if r.changed == 0 && review == 0 {
		r.body = "本期没有需要通知的新增变化或异常。"
		return store.AutomationOutcomeNoChange, 0
	}
	return store.AutomationOutcomeSucceeded, review
}

func maintenanceScope(label string, ids []int64) string {
	const limit = 12
	var refs []string
	for _, id := range ids[:min(len(ids), limit)] {
		refs = append(refs, fmt.Sprintf("#%d", id))
	}
	text := label + " " + strings.Join(refs, "、")
	if len(ids) > limit {
		text += fmt.Sprintf(" 等，共 %d 项", len(ids))
	}
	return text
}
