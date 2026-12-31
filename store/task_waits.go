package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type WaitSegment struct {
	ID       int64      `json:"id"`
	Title    string     `json:"title"`
	Stage    string     `json:"stage"`
	Since    *time.Time `json:"since,omitempty"`
	End      *time.Time `json:"end,omitempty"`
	Seconds  *int64     `json:"seconds,omitempty"`
	InWindow *int64     `json:"window_seconds,omitempty"`
}

type WaitStats struct {
	Stage   string       `json:"stage"`
	Open    int          `json:"open"`
	Ended   int          `json:"ended"`
	Unknown int          `json:"unknown"`
	Seconds int64        `json:"window_seconds"`
	Longest *WaitSegment `json:"longest,omitempty"`
}

// Actors are people who can act now. Do not attribute past waiting to
// today's assignee or turn overlapping intervals into staff hours.
type WaitTask struct {
	ID       int64      `json:"id"`
	Title    string     `json:"title"`
	Status   string     `json:"status"`
	Deadline *time.Time `json:"deadline,omitempty"`
	Assignee string     `json:"assignee"`
	Action   string     `json:"action"`
	Actors   []string   `json:"actors"`
	deps     []int64
}

type ActiveWait struct {
	WaitSegment
	Revision   int64      `json:"revision"`
	Current    WaitTask   `json:"current"`
	Upstream   []WaitTask `json:"upstream"`
	Downstream []WaitTask `json:"downstream"`
	Affected   int        `json:"affected"`
	Blocking   int        `json:"blocking"`
	Returns    int        `json:"returns"`
}

type WaitReport struct {
	At     time.Time    `json:"at"`
	Days   int          `json:"days"`
	Total  int          `json:"total"`
	Stages []WaitStats  `json:"stages"`
	Items  []ActiveWait `json:"items"`
}

// Non-accepted prerequisites are the same predicate as unmetDependencyCountSQL.
// Merge adjacent or overlapping intervals before counting time. A status
// update on either side must not restart a continuous dependency wait.
const waitSegmentsSQL = `WITH recent AS MATERIALIZED (
 SELECT *,tstzrange(started_at,ended_at,'[)') span
 FROM task_flow_spans
 WHERE (ended_at IS NULL OR ended_at>$1) AND status<>'accepted'
), overlaps_by_task AS (
 SELECT w.task_id, w.span * p.span AS during,
  (w.partial AND w.started_at>=p.started_at) OR (p.partial AND p.started_at>=w.started_at) AS unknown_start
 FROM recent w CROSS JOIN LATERAL unnest(w.depends_on) edge(id)
 JOIN recent p ON p.task_id=edge.id
 WHERE w.status IN ('pending','in_progress') AND w.span && p.span
), merged AS (
 SELECT task_id,range_agg(during) AS spans,
    min(lower(during)) FILTER (WHERE unknown_start) AS unknown_at
 FROM overlaps_by_task GROUP BY task_id
), waits AS (
 SELECT task_id,'dependency' stage,lower(r) started_at,upper(r) ended_at,
        coalesce(lower(r)=unknown_at,false) partial
 FROM merged, LATERAL unnest(spans) r
 UNION ALL
 SELECT task_id,CASE WHEN status='done' THEN 'review' ELSE 'input' END,
        started_at,ended_at,partial
 FROM recent WHERE status IN ('awaiting_input','done')
)
SELECT w.task_id,left(t.title,120),w.stage,w.started_at,w.ended_at,w.partial,t.revision,
 CASE WHEN $2::bigint>0 AND w.ended_at IS NULL THEN EXISTS (
   SELECT 1 FROM day_reminders d WHERE d.user_id=$2 AND d.kind='task'
   AND d.source_id=t.id AND d.version=t.revision AND d.remind_at>now()) ELSE false END
FROM waits w JOIN tasks t ON t.id=w.task_id
ORDER BY w.started_at,w.task_id`

func (s *Store) TaskWaits(ctx context.Context, viewer int64, days, limit, offset int) (*WaitReport, error) {
	return s.taskWaits(ctx, viewer, days, limit, offset, nil)
}

// DailyTaskWaits only filters the recipient's outgoing brief. The dashboard
// and task_waits still show every wait, including personally deferred items.
func (s *Store) DailyTaskWaits(ctx context.Context, viewer int64, shown []DailyWorkItem, limit int) (*WaitReport, error) {
	listed := make(map[int64]int64, len(shown))
	for _, item := range shown {
		if item.Kind == "task" && (item.Status == TaskDone || item.NeedsInput) {
			listed[item.ID] = item.Revision
		}
	}
	return s.taskWaits(ctx, viewer, 7, limit, 0, listed)
}

func (s *Store) taskWaits(ctx context.Context, viewer int64, days, limit, offset int, listed map[int64]int64) (*WaitReport, error) {
	if viewer <= 0 || days < 1 || days > 90 || limit < 1 || limit > 50 || offset < 0 {
		return nil, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	r := &WaitReport{Days: days, Stages: []WaitStats{{Stage: "input"}, {Stage: "dependency"}, {Stage: "review"}}, Items: []ActiveWait{}}
	var ok bool
	if err = tx.QueryRow(ctx, `SELECT now(),EXISTS(SELECT 1 FROM users WHERE id=$1 AND status='active' AND is_superadmin AND NOT is_worker)`, viewer).Scan(&r.At, &ok); err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrForbidden
	}
	start := r.At.Add(-time.Duration(days) * 24 * time.Hour)
	var reminderOwner int64
	if listed != nil {
		reminderOwner = viewer
	}
	rows, err := tx.Query(ctx, waitSegmentsSQL, start, reminderOwner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seg WaitSegment
		var since time.Time
		var partial, deferred bool
		var revision int64
		if err = rows.Scan(&seg.ID, &seg.Title, &seg.Stage, &since, &seg.End, &partial, &revision, &deferred); err != nil {
			return nil, err
		}
		for i := range r.Stages {
			st := &r.Stages[i]
			if st.Stage != seg.Stage {
				continue
			}
			end := r.At
			if seg.End == nil {
				st.Open++
			} else {
				end = *seg.End
				st.Ended++
			}
			if partial {
				st.Unknown++
			} else {
				seg.Since = &since
				secs := max(int64(0), int64(end.Sub(since)/time.Second))
				seg.Seconds = &secs
				clipped := secs
				if since.Before(start) {
					clipped = max(0, int64(end.Sub(start)/time.Second))
				}
				seg.InWindow = &clipped
				st.Seconds += clipped
				if st.Longest == nil || clipped > *st.Longest.InWindow {
					st.Longest = &seg
				}
			}
			// Filter before the limit, so a duplicate doesn't displace
			// someone else's actionable review. Preserve the full statistics.
			if shown, ok := listed[seg.ID]; seg.End == nil && !deferred && (!ok || shown != revision) {
				r.Items = append(r.Items, ActiveWait{WaitSegment: seg, Revision: revision})
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	r.Total = len(r.Items)
	// The query already sorts oldest first. Unknown starts cannot outrank a
	// measured longest wait but still remain visible in the queue.
	slices.SortStableFunc(r.Items, func(a, b ActiveWait) int {
		if (a.Since == nil) == (b.Since == nil) {
			return 0
		}
		if a.Since == nil {
			return 1
		}
		return -1
	})
	a := min(offset, r.Total)
	r.Items = slices.Clone(r.Items[a : a+min(limit, r.Total-a)])
	if len(r.Items) > 0 {
		if err = fillWaitTasks(ctx, tx, r.Items); err != nil {
			return nil, err
		}
	}
	return r, tx.Commit(ctx)
}

func fillWaitTasks(ctx context.Context, tx pgx.Tx, items []ActiveWait) error {
	ids := make([]int64, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	rows, err := tx.Query(ctx, `WITH selected AS (
 SELECT id FROM tasks WHERE id=ANY($1)
 UNION SELECT unnest(depends_on) FROM tasks WHERE id=ANY($1)
 UNION SELECT id FROM tasks WHERE status IN ('pending','in_progress','awaiting_input') AND depends_on && $1)
 SELECT t.id,left(t.title,120),t.status,t.deadline,a.name,t.depends_on,
 CASE WHEN t.status='done' THEN ARRAY(SELECT v.name FROM users v WHERE v.status='active'
   AND (v.id=t.assigner_id AND v.id<>t.assignee_id OR EXISTS (
     SELECT 1 FROM task_participants p WHERE p.task_id=t.id AND p.user_id=v.id AND p.role='reviewer'))
   ORDER BY (v.id=t.assigner_id) DESC,v.id)
 WHEN t.status IN ('awaiting_input','split','cancelled') THEN
    CASE WHEN g.status='active' THEN ARRAY[g.name] ELSE '{}'::text[] END
 WHEN a.status='active' THEN ARRAY[a.name] ELSE '{}'::text[] END,
 (SELECT count(*) FROM task_outcomes o WHERE o.task_id=t.id AND outcome='rejected'),`+unmetDependencyCountSQL+`
 FROM tasks t JOIN selected s ON s.id=t.id JOIN users a ON t.assignee_id=a.id JOIN users g ON t.assigner_id=g.id
 WHERE t.status<>'accepted' ORDER BY t.deadline NULLS LAST,t.id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tasks []WaitTask
	returns := make(map[int64]int)
	for rows.Next() {
		var task WaitTask
		var n, blocked int
		if err = rows.Scan(&task.ID, &task.Title, &task.Status, &task.Deadline, &task.Assignee, &task.deps, &task.Actors, &n, &blocked); err != nil {
			return err
		}
		switch task.Status {
		case TaskDone:
			task.Action = "验收"
		case TaskAwaitingInput:
			task.Action = "补充信息"
		case TaskSplit, TaskCancelled:
			task.Action = "核对前置关系"
		default:
			task.Action = "提交交付"
			if blocked > 0 {
				task.Action = "核对更早的前置任务"
			}
		}
		if len(task.Actors) == 0 {
			task.Action = "需管理员协调"
		}
		returns[task.ID] = n
		tasks = append(tasks, task)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for i := range items {
		e := &items[i]
		e.Returns = returns[e.ID]
		e.Upstream = []WaitTask{}
		e.Downstream = []WaitTask{}
		for _, t := range tasks {
			if t.ID == e.ID {
				e.Current = t
				break
			}
		}
		for _, t := range tasks {
			if slices.Contains(e.Current.deps, t.ID) {
				e.Blocking++
				if len(e.Upstream) < 10 {
					e.Upstream = append(e.Upstream, t)
				}
			}
			if slices.Contains(t.deps, e.ID) && (t.Status == TaskPending || t.Status == TaskInProgress || t.Status == TaskAwaitingInput) {
				e.Affected++
				if len(e.Downstream) < 10 {
					e.Downstream = append(e.Downstream, t)
				}
			}
		}
		if e.Stage == "dependency" {
			e.Current.Actors = []string{}
			e.Current.Action = "先处理前置"
		}
	}
	return nil
}

func (w ActiveWait) NextAction() string {
	t := w.Current
	if w.Stage == "dependency" && len(w.Upstream) > 0 {
		t = w.Upstream[0]
	}
	return strings.TrimSpace(strings.Join(t.Actors, "、") + " " + t.Action)
}
