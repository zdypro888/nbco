package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zdypro888/nbco/workerproto"
)

// Preview and assignment use the same PostgreSQL case folding and literal
// substring matching. Neither SQL fragment incorporates caller-provided text.
const practiceInputSQL = `lower(concat_ws(E'\n',r.title,r.goal,r.description,r.acceptance))`
const practiceTermSQL = `strpos(e.input,lower(term))>0`

// A model never receives the database identity, procedure, source delivery,
// assignee, work directory or the scope key. Indices are local to one call.
type PracticeOption struct {
	Index       int    `json:"index"`
	Trigger     string `json:"trigger"`
	Summary     string `json:"summary"`
	Constraints string `json:"constraints,omitempty"`
	id          int64
	version     int
}

type PracticeMatchInput struct {
	Title       string           `json:"title"`
	Goal        string           `json:"goal,omitempty"`
	Description string           `json:"description,omitempty"`
	Acceptance  string           `json:"acceptance,omitempty"`
	Options     []PracticeOption `json:"options"`
}

// PracticeMatcher chooses a one-based option, or zero to abstain.
type PracticeMatcher func(context.Context, PracticeMatchInput) (int, error)

// Both reads use the actual lease and the same project, task kind, topic and
// review boundaries. Only the final, short assignment statement takes locks.
const eligiblePracticeSQL = `SELECT t.id AS task_id,t.project_id,t.kind,r.scope_type,r.scope_key,a.id AS attempt_id,
			` + practiceInputSQL + ` AS input
		FROM tasks t
		JOIN projects pr ON pr.id=t.project_id AND pr.status='active'
		JOIN worker_runs r ON r.task_id=t.id AND r.task_revision=t.revision AND r.worker_id=t.assignee_id
		JOIN worker_run_attempts a ON a.run_id=r.id AND a.claim_id=r.claim_id AND a.worker_id=r.worker_id
		WHERE t.id=$1 AND r.id=$2 AND r.worker_id=$3 AND r.claim_id=$4
		  AND t.status='in_progress' AND r.status='claimed' AND a.status='claimed'
		  AND r.executor='agent' AND r.scope_type<>ALL($5) AND r.scope_key<>'' AND r.result_handler=''
		  AND NOT EXISTS (SELECT 1 FROM task_progress WHERE task_id=t.id AND review_outcome IS NOT NULL)`

const practiceScopeSQL = `FROM eligible e
		JOIN worker_practices p ON p.project_id=e.project_id AND p.task_kind=e.kind
		JOIN worker_run_attempts source ON source.id=p.source_attempt_id
		JOIN worker_runs origin ON origin.id=source.run_id
		  AND origin.scope_type=e.scope_type AND origin.scope_key=e.scope_key
		JOIN worker_practice_versions v ON v.practice_id=p.id AND v.version=p.version
		LEFT JOIN worker_practice_trials prior ON prior.task_id=e.task_id
		CROSS JOIN LATERAL (
			SELECT max(char_length(term)) AS specificity
			FROM unnest(string_to_array(v.content::jsonb->>'trigger','、')) AS term
			WHERE ` + practiceTermSQL + `
		) hit
		WHERE p.status IN ('active','compare')
		  AND (prior.task_id IS NULL OR (prior.practice_id=p.id AND prior.version=p.version AND prior.review_id IS NULL))`

const practiceOrderSQL = `-- Use reported adoption for ranking, while comparison reports
		-- retain *all* reviewed assignments in their original arms.
		ORDER BY hit.specificity DESC NULLS LAST, (
			SELECT (1.0 + count(*) FILTER (WHERE review.review_outcome='accepted')) / (2 + count(*))
			FROM worker_practice_trials x JOIN task_progress review ON review.id=x.review_id
			WHERE x.practice_id=p.id AND x.version=p.version AND x.used AND x.arm<>'control'
		) DESC, p.updated_at DESC,p.id DESC`

// AssignWorkerPractice retains local matching for callers without a model.
func (s *Store) AssignWorkerPractice(ctx context.Context, run *WorkerRun, task *Task, engine string) (*workerproto.Practice, error) {
	return s.AssignWorkerPracticeWithMatcher(ctx, run, task, engine, nil)
}

// A literal release or pinned trial takes precedence. A control is already
// assigned even though there is no text to return to the worker.
func (s *Store) AssignWorkerPracticeWithMatcher(ctx context.Context, run *WorkerRun, task *Task, engine string, choose PracticeMatcher) (*workerproto.Practice, error) {
	if !run.ProjectAgent(task) || run.ClaimID == "" {
		return nil, nil
	}
	item, assigned, err := s.assignPractice(ctx, run, task, engine, PracticeOption{})
	if err != nil || assigned || choose == nil {
		return item, err
	}
	opts, err := s.practiceOptions(ctx, run, task)
	if err != nil || len(opts) == 0 {
		return nil, err
	}
	input := PracticeMatchInput{
		Title: practiceText(run.Title, 300), Goal: practiceText(run.Goal, 500),
		Description: practiceText(run.Description, 1000), Acceptance: practiceText(run.Acceptance, 600),
		Options: opts,
	}
	index, err := choose(ctx, input)
	if err != nil || index == 0 {
		return nil, err
	}
	if index < 1 || index > len(opts) {
		return nil, ErrInvalidPractice
	}
	// The release can have been paused or replaced while inference ran.
	// A stale decision must not enroll a trial or silently pick a new version.
	item, _, err = s.assignPractice(ctx, run, task, engine, opts[index-1])
	return item, err
}

func (s *Store) practiceOptions(ctx context.Context, run *WorkerRun, task *Task) ([]PracticeOption, error) {
	rows, err := s.pool.Query(ctx, `WITH eligible AS MATERIALIZED (`+eligiblePracticeSQL+`)
		SELECT p.id,p.version,v.content::jsonb->>'trigger',v.content::jsonb->>'summary',
			coalesce(v.content::jsonb->>'constraints','')
		`+practiceScopeSQL+`
		  AND v.semantic_match AND prior.task_id IS NULL
		`+practiceOrderSQL+`
		LIMIT 12`, task.ID, run.ID, run.WorkerID, run.ClaimID, excludedPracticeScopes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var options []PracticeOption
	for rows.Next() {
		var opt PracticeOption
		if err := rows.Scan(&opt.id, &opt.version, &opt.Trigger, &opt.Summary, &opt.Constraints); err != nil {
			return nil, err
		}
		opt.Index = len(options) + 1
		options = append(options, opt)
	}
	return options, rows.Err()
}

func (s *Store) assignPractice(ctx context.Context, run *WorkerRun, task *Task, engine string, selected PracticeOption) (*workerproto.Practice, bool, error) {
	var item workerproto.Practice
	var content, arm string
	err := s.pool.QueryRow(ctx, `WITH eligible AS MATERIALIZED (
		`+eligiblePracticeSQL+` FOR UPDATE OF t
	), choice AS MATERIALIZED (
		SELECT e.task_id,e.attempt_id,p.id,p.version,v.content,
			coalesce(prior.arm, CASE WHEN p.status='active' THEN 'direct'
				WHEN random()<0.5 THEN 'treatment' ELSE 'control' END) AS arm
		`+practiceScopeSQL+`
		  AND (
		    (NOT v.semantic_match AND hit.specificity IS NOT NULL AND $7::bigint=0)
		    OR (v.semantic_match AND (
		      (p.id=$7 AND p.version=$8 AND prior.task_id IS NULL)
		      OR EXISTS (SELECT 1 FROM worker_run_attempts pa WHERE pa.id=prior.attempt_id AND pa.run_id=$2)
		    ))
		  )
		`+practiceOrderSQL+`
		LIMIT 1 FOR SHARE OF p
	), assigned AS (
		INSERT INTO worker_practice_trials AS existing(task_id,practice_id,version,arm,attempt_id,builtin)
		SELECT task_id,id,version,arm,attempt_id,$6 FROM choice
		ON CONFLICT (task_id) DO UPDATE SET attempt_id=excluded.attempt_id,
			builtin=CASE WHEN existing.attempt_id=excluded.attempt_id THEN existing.builtin ELSE excluded.builtin END,
			used=CASE WHEN existing.attempt_id=excluded.attempt_id THEN existing.used END
			WHERE existing.review_id IS NULL AND existing.practice_id=excluded.practice_id
			  AND existing.version=excluded.version AND existing.arm=excluded.arm
		RETURNING practice_id,version,arm
	)
	SELECT a.practice_id,a.version,a.arm,c.content FROM assigned a JOIN choice c ON c.id=a.practice_id`,
		task.ID, run.ID, run.WorkerID, run.ClaimID, excludedPracticeScopes, engine == workerproto.EngineBuiltin,
		selected.id, selected.version).Scan(&item.ID, &item.Version, &arm, &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || arm == "control" {
		return nil, true, err
	}
	skill, err := DecodeSkillContent(content)
	if err != nil {
		return nil, true, err
	}
	item.Text = RenderSkillContent(skill)
	return &item, true, nil
}

type PracticePreviewInput struct {
	Revision     int64  `json:"revision"`
	Trigger      string `json:"trigger"`
	BaseID       int64  `json:"base_id,omitempty"`
	BaseRevision int64  `json:"base_revision,omitempty"`
}

type PracticePreview struct {
	Version int              `json:"version"`
	Terms   []string         `json:"terms"`
	Samples []PracticeSample `json:"samples"`
}

type PracticeSample struct {
	TaskID   int64    `json:"task_id"`
	Title    string   `json:"title"`
	Matches  []string `json:"matches"`
	Previous bool     `json:"previous"`
}

// PreviewWorkerPractice checks literal relevance only. Sample before matching
// so misses remain visible. Exclude every known source of the procedure and
// take the first completed run per task so rework cannot inflate coverage.
func (s *Store) PreviewWorkerPractice(ctx context.Context, id int64, in PracticePreviewInput) (*PracticePreview, error) {
	if err := checkPracticeFields(SkillContent{Trigger: in.Trigger}, 0); err != nil {
		return nil, err
	}
	normalized, err := normalizePracticeTrigger(in.Trigger)
	if err != nil {
		return nil, err
	}
	targetID, revision := id, in.Revision
	if in.BaseID != 0 || in.BaseRevision != 0 {
		base, err := practiceBase(ctx, s.pool, id, false)
		if err != nil {
			return nil, err
		}
		if base == nil || base.ID != in.BaseID || base.Revision != in.BaseRevision {
			return nil, ErrConflict
		}
		targetID, revision = base.ID, base.Revision
	}
	preview := PracticePreview{Terms: strings.Split(normalized, "、")}
	var fresh bool
	err = s.pool.QueryRow(ctx, `WITH source AS MATERIALIZED (
		SELECT p.version,p.project_id,p.task_kind,origin.scope_type,origin.scope_key,
			p.revision=$2 AND editor.revision=$5 AND p.status NOT IN ('merged','rejected') AS fresh,
			CASE WHEN p.version>0 THEN v.content::jsonb->>'trigger' END AS published
		FROM worker_practices p
		JOIN worker_practices editor ON editor.id=$4
		JOIN worker_practice_versions v ON v.practice_id=p.id AND v.version=p.version
		JOIN worker_run_attempts a ON a.id=p.source_attempt_id
		JOIN worker_runs origin ON origin.id=a.run_id
		WHERE p.id=$1
	), sources AS (
		SELECT review.task_id FROM worker_practices draft
		JOIN task_progress review ON review.id=draft.source_review_id
		WHERE draft.id IN ($1,$4) OR draft.id IN (
			SELECT source_draft_id FROM worker_practice_versions
			WHERE practice_id=$1 AND source_draft_id IS NOT NULL
		)
	), recent AS MATERIALIZED (
		SELECT t.id AS task_id,first_run.id AS run_id
		FROM source s
		JOIN tasks t ON t.project_id=s.project_id AND t.kind=s.task_kind
		CROSS JOIN LATERAL (
			SELECT id,executor,result_handler,scope_type,scope_key FROM worker_runs
			WHERE task_id=t.id AND status='completed' ORDER BY id LIMIT 1
		) first_run
		WHERE s.fresh AND NOT EXISTS (SELECT 1 FROM sources WHERE task_id=t.id)
		  AND first_run.executor='agent' AND first_run.result_handler=''
		  AND first_run.scope_type=s.scope_type AND first_run.scope_key=s.scope_key
		ORDER BY t.id DESC LIMIT 20
	), examples AS MATERIALIZED (
		SELECT recent.task_id,r.title,`+practiceInputSQL+` AS input
		FROM recent JOIN worker_runs r ON r.id=recent.run_id
	)
	SELECT s.fresh,s.version,coalesce((
		SELECT jsonb_agg(jsonb_build_object('task_id',e.task_id,'title',e.title,
			'matches',ARRAY(SELECT term FROM unnest($3::text[]) AS term WHERE `+practiceTermSQL+`),
			'previous',EXISTS(SELECT 1 FROM unnest(string_to_array(s.published,'、')) AS term WHERE `+practiceTermSQL+`)
		) ORDER BY e.task_id DESC)
		FROM examples e
	),'[]'::jsonb) FROM source s`, targetID, revision, preview.Terms, id, in.Revision).Scan(&fresh, &preview.Version, &preview.Samples)
	if err != nil {
		return nil, wrapErr(err)
	}
	if !fresh {
		return nil, ErrConflict
	}
	for i := range preview.Samples {
		preview.Samples[i].Title = practiceText(preview.Samples[i].Title, 120)
	}
	return &preview, nil
}
