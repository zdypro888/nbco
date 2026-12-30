package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/workerproto"
)

// Project practices are reviewed advice, not permissions, executable commands
// or global knowledge. Version zero is the original, private proposal.
const (
	PracticePending  = "pending"
	PracticeActive   = "active"
	PracticeCompare  = "compare"
	PracticePaused   = "paused"
	PracticeRejected = "rejected"
	PracticeMerged   = "merged"
)

var ErrInvalidPractice = errors.New("经验内容或操作无效")

// A normal project and an explicitly delegated topic (e.g. repo:billing)
// may be reused. Material imports and explicit skills have their own review
// paths. One-off tasks, commands and raw runs are not learning contexts.
var excludedPracticeScopes = []string{"", "materials", "skill", "ops", "run", "task"}

func (r *WorkerRun) PracticeSource() bool {
	return r != nil && r.TaskID != nil && r.Executor == workerproto.ExecutorAgent &&
		r.ScopeKey != "" && r.ResultHandler == "" && !slices.Contains(excludedPracticeScopes, r.ScopeType)
}

func (r *WorkerRun) ProjectAgent(t *Task) bool {
	return r.PracticeSource() && t != nil && *r.TaskID == t.ID && r.WorkerID == t.AssigneeID
}

// One-time Worker binding codes and invitation keys can be shorter than
// general API tokens. They must not be copied to a different employee.
var practiceSecrets = regexp.MustCompile(`(?i)\b(?:wbc_[a-f0-9]{24}|[a-f0-9]{32})\b`)

func practiceText(s string, limit int) string {
	s = strings.TrimSpace(textfmt.RedactSecrets(textfmt.StripReasoning(s)))
	s = practiceSecrets.ReplaceAllString(s, "[redacted]")
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return textfmt.TruncateRunes(s, limit-1)
}

// The typed outcome decides the label. Strip the timeline decoration only
// for display so an earlier rejection cannot look like the final result.
func practiceFeedback(note, outcome string, limit int) string {
	switch outcome {
	case TaskOutcomeRejected:
		note = strings.TrimPrefix(note, "🔍 验收未通过：")
	case TaskOutcomeAccepted:
		if note == "✅ 验收通过。" {
			return ""
		}
		note = strings.TrimPrefix(note, "✅ 验收通过：")
	}
	return practiceText(note, limit)
}

// recordPracticeReviewTx runs under the task lock. The transition that submitted
// this exact result advanced its revision once. A loose task_outcomes row, a
// free-form note, or a newer run after a return cannot identify a delivery.
func recordPracticeReviewTx(ctx context.Context, tx pgx.Tx, t *Task, submittedRevision, reviewID, reviewerID int64, outcome string) error {
	var attemptID int64
	var lessons string
	err := tx.QueryRow(ctx, `SELECT a.id, a.lessons
		FROM worker_runs r JOIN worker_run_attempts a ON a.run_id=r.id AND a.attempt_no=r.attempts
		WHERE r.task_id=$1 AND r.task_revision=$2 AND r.worker_id=$3 AND a.worker_id=r.worker_id
		  AND r.executor='agent' AND r.scope_type<>ALL($4) AND r.scope_key<>'' AND r.result_handler=''
		  AND r.status='completed' AND a.status='completed' AND a.finalization_kind='complete'
		  AND r.outcome='succeeded' AND a.outcome='succeeded'
		  AND EXISTS (SELECT 1 FROM users WHERE id=$5 AND NOT is_worker)
		ORDER BY r.id DESC LIMIT 1`,
		t.ID, submittedRevision-1, t.AssigneeID, excludedPracticeScopes, reviewerID).Scan(&attemptID, &lessons)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var supplied string
	err = tx.QueryRow(ctx, `UPDATE worker_practice_trials x SET review_id=$3
		FROM worker_practice_versions v
		WHERE x.task_id=$1 AND x.attempt_id=$2 AND x.review_id IS NULL
		  AND v.practice_id=x.practice_id AND v.version=x.version
		RETURNING CASE WHEN x.arm='control' THEN '' ELSE v.content END`, t.ID, attemptID, reviewID).Scan(&supplied)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if outcome != TaskOutcomeAccepted {
		return nil
	}

	var feedbackID *int64
	var feedback string
	err = tx.QueryRow(ctx, `SELECT p.id, p.content FROM task_progress p
		JOIN users u ON u.id=p.author_id AND NOT u.is_worker
		WHERE p.task_id=$1 AND p.id<$2 AND p.review_outcome='rejected'
		ORDER BY p.id DESC LIMIT 1`, t.ID, reviewID).Scan(&feedbackID, &feedback)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// Keep the review, but do not draft exact echoes. Compare the full report
	// with the assigned version before applying the draft's size budget.
	if supplied != "" && feedbackID == nil && lessons != "" {
		if method, err := DecodeSkillContent(supplied); err == nil {
			compact := func(s string) string { return strings.Join(strings.Fields(s), " ") }
			report := compact(lessons)
			if report == compact(method.Procedure) || report == compact(RenderSkillContent(method)) {
				return nil
			}
		}
	}
	feedback = practiceFeedback(feedback, TaskOutcomeRejected, 500)
	// Reserve space for the human correction when there is one.
	if feedback != "" {
		feedback = "\n交付前逐项复核此前的退回意见，并附上检查结果。\n" + feedback
	}
	lessons = practiceText(lessons, 1400-utf8.RuneCountInString(feedback))
	steps := strings.TrimSpace(lessons + feedback)
	if steps == "" {
		return nil
	}
	title := practiceText(t.Title, 120)
	if title == "" {
		title = "待补充触发条件"
	}
	content, err := EncodeSkillContent(NewSkillContent(title, title+"的交付检查", steps,
		"仅在当前任务适用时参考，按本次验收要求核实结果。"))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `WITH draft AS (
		INSERT INTO worker_practices(project_id,task_kind,source_review_id,source_attempt_id,feedback_id)
		VALUES ($1,$2,$3,$4,$5)
		RETURNING id
	)
	INSERT INTO worker_practice_versions(practice_id,version,content,mode,author_id)
	SELECT id,0,$6,'pending',$7 FROM draft`, t.ProjectID, t.Kind, reviewID, attemptID, feedbackID, content, t.AssigneeID)
	return err
}

// PracticeDecision is intentionally separate from general learning tools.
// Only a human administrator can make project evidence visible to workers.
type PracticeDecision struct {
	Revision      int64        `json:"revision"`
	Action        string       `json:"action"` // publish, revise, pause, restore, reject
	BaseID        int64        `json:"base_id,omitempty"`
	BaseRevision  int64        `json:"base_revision,omitempty"`
	Mode          string       `json:"mode,omitempty"`
	SemanticMatch bool         `json:"semantic_match,omitempty"`
	Content       SkillContent `json:"content,omitempty"`
	Restore       int          `json:"restore,omitempty"`
	Note          string       `json:"note,omitempty"`
}

func checkPracticeFields(c SkillContent, procedureLimit int) error {
	for _, f := range []struct {
		value string
		limit int
	}{{c.Trigger, 120}, {c.Summary, 160}, {c.Procedure, procedureLimit}, {c.Constraints, 400}} {
		if utf8.RuneCountInString(f.value) > f.limit || practiceText(f.value, f.limit+1) != strings.TrimSpace(f.value) ||
			strings.Contains(f.value, "[redacted]") || strings.IndexByte(f.value, 0) >= 0 {
			return fmt.Errorf("%w，请移除敏感信息、隐藏推理或超长内容", ErrInvalidPractice)
		}
	}
	return nil
}

// Only the fields explicitly submitted for editing may reach the model.
// Allow two procedures to be combined before applying the publication limit.
func (s *Store) PracticeSuggestionInput(ctx context.Context, id, revision int64, c SkillContent) (string, error) {
	var current int64
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT revision,status FROM worker_practices WHERE id=$1`, id).Scan(&current, &status); err != nil {
		return "", wrapErr(err)
	}
	if current != revision || status == PracticeRejected || status == PracticeMerged {
		return "", ErrConflict
	}
	if err := checkPracticeFields(c, 2802); err != nil {
		return "", err
	}
	if c.Validate() != nil {
		return "", fmt.Errorf("%w，请填写触发短语、摘要和操作步骤", ErrInvalidPractice)
	}
	return EncodeSkillContent(c)
}

// ParsePracticeSuggestion rejects extra fields, unsupported versions and
// anything the human reviewer could not publish.
func ParsePracticeSuggestion(raw string) (SkillContent, error) {
	c, err := DecodeSkillContent(raw)
	if err != nil {
		return SkillContent{}, err
	}
	normalized, err := validatePracticeContent(c)
	if err != nil {
		return SkillContent{}, err
	}
	return DecodeSkillContent(normalized)
}

func validatePracticeContent(c SkillContent) (string, error) {
	if c.Validate() != nil {
		return "", fmt.Errorf("%w，请填写触发短语、摘要和操作步骤", ErrInvalidPractice)
	}
	if err := checkPracticeFields(c, 1400); err != nil {
		return "", err
	}
	trigger, err := normalizePracticeTrigger(c.Trigger)
	if err != nil {
		return "", err
	}
	c.Trigger = trigger
	return EncodeSkillContent(c)
}

func normalizePracticeTrigger(trigger string) (string, error) {
	// Store the same separator the matcher uses. No regex supplied by users.
	terms := strings.FieldsFunc(trigger, func(r rune) bool { return strings.ContainsRune("，,、\n", r) })
	if len(terms) < 1 || len(terms) > 8 {
		return "", fmt.Errorf("%w，请填写 1 至 8 个触发短语", ErrInvalidPractice)
	}
	for i, term := range terms {
		term = strings.Join(strings.Fields(term), " ")
		letters := 0
		for _, r := range term {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				letters++
			}
		}
		if letters < 2 {
			return "", fmt.Errorf("%w，每个触发短语至少含两个文字或数字", ErrInvalidPractice)
		}
		terms[i] = term
	}
	return strings.Join(terms, "、"), nil
}

func (s *Store) DecideWorkerPractice(ctx context.Context, id, adminID int64, decision PracticeDecision) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id=$1 AND status='active'
		AND is_superadmin AND NOT is_worker)`, adminID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	var status string
	var version int
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT status,version,revision FROM worker_practices WHERE id=$1 FOR UPDATE`,
		id).Scan(&status, &version, &revision); err != nil {
		return wrapErr(err)
	}
	if decision.Revision != revision || status == PracticeRejected || status == PracticeMerged {
		return ErrConflict
	}
	note := practiceText(decision.Note, 400)
	switch decision.Action {
	case "reject":
		if status != PracticePending {
			return ErrConflict
		}
		status = PracticeRejected
	case "pause":
		if status != PracticeActive && status != PracticeCompare {
			return ErrConflict
		}
		status = PracticePaused
	case "publish", "restore", "revise":
		if decision.Mode != PracticeActive && decision.Mode != PracticeCompare {
			return ErrInvalidPractice
		}
		var restored *int
		semantic := decision.SemanticMatch
		var content string
		if decision.Action == "restore" {
			if decision.Restore <= 0 || decision.Restore >= version {
				return ErrInvalidPractice
			}
			if err := tx.QueryRow(ctx, `SELECT content,semantic_match FROM worker_practice_versions
				WHERE practice_id=$1 AND version=$2`, id, decision.Restore).Scan(&content, &semantic); err != nil {
				return wrapErr(err)
			}
			restored = &decision.Restore
		} else {
			content, err = validatePracticeContent(decision.Content)
			if err != nil {
				return err
			}
		}
		var sourceDraft *int64
		if decision.Action == "revise" {
			if status != PracticePending {
				return ErrConflict
			}
			base, err := practiceBase(ctx, tx, id, true)
			if err != nil {
				return err
			}
			if base == nil || decision.BaseID != base.ID || decision.BaseRevision != base.Revision {
				return ErrConflict
			}
			draftID := id
			sourceDraft = &draftID
			id, version = base.ID, base.Version
			if _, err := tx.Exec(ctx, `UPDATE worker_practices SET status='merged',revision=revision+1,
				note=$2,updated_by=$3,updated_at=now() WHERE id=$1`, draftID, note, adminID); err != nil {
				return err
			}
		}
		version++
		status = decision.Mode
		if _, err := tx.Exec(ctx, `INSERT INTO worker_practice_versions
			(practice_id,version,content,mode,restored_from,author_id,note,source_draft_id,semantic_match)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, version, content, status, restored, adminID, note, sourceDraft, semantic); err != nil {
			return err
		}
	default:
		return ErrInvalidPractice
	}
	if _, err := tx.Exec(ctx, `UPDATE worker_practices SET status=$2, version=$3, revision=revision+1,
		note=$4, updated_by=$5, updated_at=now() WHERE id=$1`, id, status, version, note, adminID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PracticeBase distinguishes the version the worker said it used from the
// current editable release. The latter can change during a long rework cycle.
type PracticeBase struct {
	ID            int64        `json:"id"`
	Revision      int64        `json:"revision"`
	UsedVersion   int          `json:"used_version"`
	Version       int          `json:"version"`
	Mode          string       `json:"mode"`
	SemanticMatch bool         `json:"semantic_match"`
	Content       SkillContent `json:"content"`
}

// Reconstruct the link from the two official reviews. Neither a client-supplied
// practice ID nor a text match can authorize editing an unrelated procedure.
func practiceBase(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, draftID int64, lock bool) (*PracticeBase, error) {
	query := `SELECT target.id,target.revision,x.version,target.version,target.status,v.content::jsonb,v.semantic_match
		FROM worker_practices draft
		JOIN task_progress accepted ON accepted.id=draft.source_review_id
		JOIN worker_practice_trials x ON x.task_id=accepted.task_id AND x.used AND x.arm<>'control'
		JOIN task_progress rejected ON rejected.id=x.review_id AND rejected.task_id=accepted.task_id
		JOIN worker_run_attempts first_attempt ON first_attempt.id=x.attempt_id
		JOIN worker_runs original ON original.id=first_attempt.run_id
		JOIN worker_run_attempts final_attempt ON final_attempt.id=draft.source_attempt_id
		JOIN worker_runs corrected ON corrected.id=final_attempt.run_id
			AND corrected.scope_type=original.scope_type AND corrected.scope_key=original.scope_key
		JOIN worker_practices target ON target.id=x.practice_id AND target.project_id=draft.project_id
			AND target.task_kind=draft.task_kind AND target.status IN ('active','compare')
		JOIN worker_practice_versions v ON v.practice_id=target.id AND v.version=target.version
		WHERE draft.id=$1 AND draft.status='pending' AND accepted.review_outcome='accepted'
		  AND rejected.review_outcome='rejected' AND rejected.id<accepted.id`
	if lock {
		query += " FOR UPDATE OF target"
	}
	var base PracticeBase
	err := q.QueryRow(ctx, query, draftID).Scan(&base.ID, &base.Revision, &base.UsedVersion, &base.Version, &base.Mode, &base.Content, &base.SemanticMatch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &base, nil
}
