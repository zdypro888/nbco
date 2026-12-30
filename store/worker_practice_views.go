package store

import (
	"context"
	"time"
)

// Each task contributes the state of its last matched attempt. Reclaimed is
// a subset, not another sample. A missing report or token count stays unknown.
type PracticeStats struct {
	Arm           string `json:"arm"`
	Assigned      int    `json:"assigned"`
	Delivered     int    `json:"delivered"`
	Failed        int    `json:"failed"`
	Claimed       int    `json:"claimed"`
	RetryWait     int    `json:"retry_wait"`
	AwaitingInput int    `json:"awaiting_input"`
	Released      int    `json:"released"`
	Expired       int    `json:"expired"`
	Cancelled     int    `json:"cancelled"`
	Reclaimed     int    `json:"reclaimed"`
	Reported      int    `json:"reported"`
	Used          int    `json:"used"`
	UsedReviewed  int    `json:"used_reviewed"`
	UsedAccepted  int    `json:"used_accepted"`
	Accepted      int    `json:"accepted"`
	Rejected      int    `json:"rejected"`
	TokenSamples  int    `json:"token_samples"`
	Tokens        int64  `json:"tokens"`
}

type PracticeVersion struct {
	SourceDraftID *int64          `json:"source_draft_id,omitempty"`
	Version       int             `json:"version"`
	Content       SkillContent    `json:"content"`
	Mode          string          `json:"mode"`
	SemanticMatch bool            `json:"semantic_match"`
	RestoredFrom  *int            `json:"restored_from,omitempty"`
	Author        string          `json:"author"`
	Note          string          `json:"note"`
	CreatedAt     time.Time       `json:"created_at"`
	Stats         []PracticeStats `json:"stats"`
}

type PracticeReview struct {
	TaskID    int64     `json:"task_id"`
	Title     string    `json:"title"`
	Version   int       `json:"version"`
	Arm       string    `json:"arm"`
	Used      *bool     `json:"used,omitempty"`
	Outcome   string    `json:"outcome"`
	Feedback  string    `json:"feedback"`
	CreatedAt time.Time `json:"created_at"`
}

type WorkerPractice struct {
	Base          *PracticeBase     `json:"base,omitempty"`
	MergedInto    *int64            `json:"merged_into,omitempty"`
	MergedVersion *int              `json:"merged_version,omitempty"`
	ID            int64             `json:"id"`
	Revision      int64             `json:"revision"`
	Status        string            `json:"status"`
	UpdatedAt     time.Time         `json:"updated_at"`
	UpdatedBy     string            `json:"updated_by"`
	Note          string            `json:"note"`
	ProjectID     int64             `json:"project_id"`
	Project       string            `json:"project"`
	ScopeKey      string            `json:"scope_key"`
	TaskKind      string            `json:"task_kind"`
	TaskID        int64             `json:"task_id"`
	Title         string            `json:"title"`
	RunID         int64             `json:"run_id"`
	Worker        string            `json:"worker"`
	Reviewer      string            `json:"reviewer"`
	AcceptedAt    time.Time         `json:"accepted_at"`
	Feedback      string            `json:"feedback"`
	Current       PracticeVersion   `json:"current"`
	History       []PracticeVersion `json:"history,omitempty"`
	Reviews       []PracticeReview  `json:"reviews,omitempty"`
}

// Do not join raw model calls onto reviews. Multiple calls must count as one
// submission. Older releases retain their own results after edits and restores.
const practiceVersionStatsSQL = `SELECT v.version,v.content::jsonb,v.mode,v.semantic_match,v.restored_from,author.name,
		v.note,v.created_at,v.source_draft_id,coalesce(metrics.stats,'[]'::jsonb)
	FROM worker_practice_versions v
	JOIN users author ON author.id=v.author_id
	LEFT JOIN LATERAL (
		SELECT jsonb_agg(to_jsonb(by_arm) ORDER BY by_arm.arm) AS stats FROM (
			SELECT x.arm,count(*) AS assigned,
				count(*) FILTER (WHERE a.outcome='succeeded') AS delivered,
				count(*) FILTER (WHERE a.outcome='failed') AS failed,
				count(*) FILTER (WHERE a.status='claimed') AS claimed,
				count(*) FILTER (WHERE a.status='retry_wait') AS retry_wait,
				count(*) FILTER (WHERE a.status='awaiting_input') AS awaiting_input,
				count(*) FILTER (WHERE a.status='released') AS released,
				count(*) FILTER (WHERE a.status='expired') AS expired,
				count(*) FILTER (WHERE a.status='cancelled') AS cancelled,
				count(*) FILTER (WHERE a.attempt_no>1) AS reclaimed,
				-- A completed attempt can explicitly report failure. Preserve
				-- its raw report, but measure adoption only among deliveries.
				count(x.used) FILTER (WHERE a.outcome='succeeded') AS reported,
				count(*) FILTER (WHERE a.outcome='succeeded' AND x.used) AS used,
				count(x.review_id) FILTER (WHERE x.used) AS used_reviewed,
				count(*) FILTER (WHERE x.used AND review.review_outcome='accepted') AS used_accepted,
				count(*) FILTER (WHERE review.review_outcome='accepted') AS accepted,
				count(*) FILTER (WHERE review.review_outcome='rejected') AS rejected,
				count(usage.tokens) AS token_samples, coalesce(sum(usage.tokens),0) AS tokens
			FROM worker_practice_trials x
			JOIN worker_run_attempts a ON a.id=x.attempt_id
			LEFT JOIN task_progress review ON review.id=x.review_id
			LEFT JOIN LATERAL (
				SELECT sum(input_tokens+output_tokens) AS tokens FROM ai_usage
				WHERE worker_attempt_id=x.attempt_id AND x.review_id IS NOT NULL AND x.builtin
					AND kind='worker_llm' AND input_tokens+output_tokens>0
			) usage ON true
			WHERE x.practice_id=v.practice_id AND x.version=v.version GROUP BY x.arm
		) by_arm
	) metrics ON true`

func (v *PracticeVersion) scanArgs() []any {
	return []any{&v.Version, &v.Content, &v.Mode, &v.SemanticMatch, &v.RestoredFrom, &v.Author, &v.Note, &v.CreatedAt, &v.SourceDraftID, &v.Stats}
}

func (s *Store) ListWorkerPractices(ctx context.Context, status string, limit, offset int) ([]WorkerPractice, error) {
	return s.workerPractices(ctx, 0, status, limit, offset)
}

func (s *Store) workerPractices(ctx context.Context, id int64, status string, limit, offset int) ([]WorkerPractice, error) {
	switch status {
	case "", PracticeActive, PracticeCompare, PracticePending, PracticePaused, PracticeRejected, PracticeMerged:
	default:
		return nil, ErrInvalidPractice
	}
	if limit < 1 || limit > 100 || offset < 0 {
		return nil, ErrInvalidPractice
	}
	rows, err := s.pool.Query(ctx, `WITH page AS (
		SELECT * FROM worker_practices WHERE ($1::bigint=0 OR id=$1) AND ($2='' OR status=$2)
		ORDER BY (status='pending') DESC,updated_at DESC,id DESC LIMIT $3 OFFSET $4
	)
	SELECT p.id,p.revision,p.status,p.updated_at,coalesce(editor.name,''),p.note,
		p.project_id,pr.name,p.task_kind,r.scope_key,src.task_id,r.title,r.id,w.name,reviewer.name,src.created_at,
		coalesce(feedback.content,''),merged.practice_id,merged.version,current_release.*
	FROM page p
	JOIN projects pr ON pr.id=p.project_id
	JOIN worker_run_attempts a ON a.id=p.source_attempt_id
	JOIN worker_runs r ON r.id=a.run_id
	JOIN users w ON w.id=a.worker_id
	JOIN task_progress src ON src.id=p.source_review_id
	JOIN users reviewer ON reviewer.id=src.author_id
	LEFT JOIN users editor ON editor.id=p.updated_by
	LEFT JOIN task_progress feedback ON feedback.id=p.feedback_id
	LEFT JOIN worker_practice_versions merged ON merged.source_draft_id=p.id
	CROSS JOIN LATERAL (`+practiceVersionStatsSQL+` WHERE v.practice_id=p.id AND v.version=p.version) current_release
	ORDER BY (p.status='pending') DESC,p.updated_at DESC,p.id DESC`, id, status, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkerPractice, 0)
	for rows.Next() {
		var p WorkerPractice
		dest := []any{&p.ID, &p.Revision, &p.Status, &p.UpdatedAt, &p.UpdatedBy, &p.Note,
			&p.ProjectID, &p.Project, &p.TaskKind, &p.ScopeKey, &p.TaskID, &p.Title, &p.RunID, &p.Worker, &p.Reviewer, &p.AcceptedAt, &p.Feedback,
			&p.MergedInto, &p.MergedVersion}
		if err := rows.Scan(append(dest, p.Current.scanArgs()...)...); err != nil {
			return nil, err
		}
		p.ScopeKey = practiceText(p.ScopeKey, 160)
		p.Title = practiceText(p.Title, 180)
		p.Feedback = practiceFeedback(p.Feedback, TaskOutcomeRejected, 600)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) WorkerPracticeByID(ctx context.Context, id int64) (*WorkerPractice, error) {
	if id <= 0 {
		return nil, ErrNotFound
	}
	items, err := s.workerPractices(ctx, id, "", 1, 0)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrNotFound
	}
	item := &items[0]
	if item.Current.Version == 0 {
		if item.Status == PracticePending && item.Feedback != "" {
			item.Base, err = practiceBase(ctx, s.pool, id, false)
		}
		return item, err
	}
	rows, err := s.pool.Query(ctx, practiceVersionStatsSQL+`
		WHERE v.practice_id=$1 AND v.version<$2 ORDER BY v.version DESC`, id, item.Current.Version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v PracticeVersion
		if err := rows.Scan(v.scanArgs()...); err != nil {
			return nil, err
		}
		item.History = append(item.History, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A bounded sample for the next human revision. The full denominator
	// above is independent of the size of this list.
	reviews, err := s.pool.Query(ctx, `SELECT x.task_id,r.title,x.version,x.arm,x.used,p.review_outcome,p.content,p.created_at
		FROM worker_practice_trials x
		JOIN task_progress p ON p.id=x.review_id
		JOIN worker_run_attempts a ON a.id=x.attempt_id
		JOIN worker_runs r ON r.id=a.run_id
		WHERE x.practice_id=$1 AND x.version<=$2 ORDER BY p.id DESC LIMIT 20`, id, item.Current.Version)
	if err != nil {
		return nil, err
	}
	defer reviews.Close()
	for reviews.Next() {
		var r PracticeReview
		if err := reviews.Scan(&r.TaskID, &r.Title, &r.Version, &r.Arm, &r.Used, &r.Outcome, &r.Feedback, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Title = practiceText(r.Title, 180)
		r.Feedback = practiceFeedback(r.Feedback, r.Outcome, 600)
		item.Reviews = append(item.Reviews, r)
	}
	return item, reviews.Err()
}
