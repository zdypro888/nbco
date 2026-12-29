package store

import (
	"context"
	"time"
)

// Check the actual last decision before filtering by outcome. An acceptance
// supersedes any earlier return. Ordinary notes are never decisions.
const lastReviewSQL = `SELECT id, task_id, author_id, content, created_at, review_outcome
	FROM task_progress WHERE task_id = requested.task_id AND review_outcome IS NOT NULL
	ORDER BY id DESC LIMIT 1`

// LatestTaskUpdates returns the latest note and any outstanding review
// feedback in one round trip. Each lookup stops at its first index match.
func (s *Store) LatestTaskUpdates(ctx context.Context, taskIDs []int64) (map[int64]Progress, map[int64]Progress, error) {
	latest := make(map[int64]Progress, len(taskIDs))
	feedback := make(map[int64]Progress)
	if len(taskIDs) == 0 {
		return latest, feedback, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT p.id, p.task_id, p.author_id, p.content, p.created_at,
			r.id, r.author_id, r.content, r.created_at
		FROM unnest($1::bigint[]) requested(task_id)
		CROSS JOIN LATERAL (
			SELECT id, task_id, author_id, content, created_at FROM task_progress
			WHERE task_id=requested.task_id ORDER BY id DESC LIMIT 1
		) p
		LEFT JOIN LATERAL (`+lastReviewSQL+`) r ON r.review_outcome='rejected'`, taskIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Progress
		var id, authorID *int64
		var content *string
		var at *time.Time
		if err := rows.Scan(&p.ID, &p.TaskID, &p.AuthorID, &p.Content, &p.CreatedAt, &id, &authorID, &content, &at); err != nil {
			return nil, nil, err
		}
		latest[p.TaskID] = p
		if id != nil {
			feedback[p.TaskID] = Progress{ID: *id, TaskID: p.TaskID, AuthorID: *authorID, Content: *content, CreatedAt: *at}
		}
	}
	return latest, feedback, rows.Err()
}

// ReviewFeedbackRunes leaves room for the entire 12,000-character Web
// review and the service's decision label, separately from execution logs.
const ReviewFeedbackRunes = 16000

// RecentTaskProgress returns ordinary notes newest first and the latest
// unresolved review separately. An old reviewer note must survive a long run.
// The two bounded index lookups share one database snapshot.
func (s *Store) RecentTaskProgress(ctx context.Context, taskID int64, count, chars int) ([]Progress, *Progress, error) {
	if count <= 0 || chars <= 0 {
		return nil, nil, ErrConflict
	}
	rows, err := s.pool.Query(ctx, `WITH requested(task_id) AS (VALUES ($1::bigint)),
		review AS (
			SELECT r.* FROM requested CROSS JOIN LATERAL (`+lastReviewSQL+`) r WHERE r.review_outcome='rejected'
		)
		(SELECT id,author_id,left(content,$3),created_at,false AS pinned FROM task_progress
		 WHERE task_id=$1 AND id IS DISTINCT FROM (SELECT id FROM review) ORDER BY id DESC LIMIT $2)
		UNION ALL
		SELECT id,author_id,left(content,$4),created_at,true FROM review
		ORDER BY id DESC`, taskID, count, chars+1, ReviewFeedbackRunes+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var notes []Progress
	var feedback *Progress
	for rows.Next() {
		p := Progress{TaskID: taskID}
		var pinned bool
		if err := rows.Scan(&p.ID, &p.AuthorID, &p.Content, &p.CreatedAt, &pinned); err != nil {
			return nil, nil, err
		}
		if pinned {
			p.Content = truncateRunes(p.Content, ReviewFeedbackRunes)
			feedback = &p
		} else {
			p.Content = truncateRunes(p.Content, chars)
			notes = append(notes, p)
		}
	}
	return notes, feedback, rows.Err()
}

// RecentWorkerHistory reads only the end of a claimed run's own history.
// Feedback is reserved separately, even after many intervening logs. The
// extra character lets the caller signal clipping without fetching all text.
func (s *Store) RecentWorkerHistory(ctx context.Context, run *WorkerRun, count, chars int) (newest []string, feedback string, err error) {
	if run == nil || count <= 0 || chars <= 0 {
		return nil, "", ErrConflict
	}
	if run.TaskID == nil {
		err = s.pool.QueryRow(ctx, `SELECT ARRAY(SELECT left(content, $3) FROM worker_run_progress
			WHERE run_id=$1 ORDER BY id DESC LIMIT $2)`, run.ID, count, chars+1).Scan(&newest)
		return
	}
	notes, review, err := s.RecentTaskProgress(ctx, *run.TaskID, count, chars)
	if err != nil {
		return nil, "", err
	}
	for _, p := range notes {
		newest = append(newest, p.Content)
	}
	if review != nil {
		feedback = review.Content
	}
	return newest, feedback, nil
}
