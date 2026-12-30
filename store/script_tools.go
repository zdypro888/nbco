package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type ScriptTool struct {
	ID               int64
	Name             string
	Description      string
	Runtime          string
	InputSchema      []byte
	Source           string
	Enabled          bool
	RequiredAction   string
	CreatedBy        int64
	LastTestResult   string
	TestedSourceHash string
	LastTestOK       bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
	Version          int64
	Packages         []string
	TestedRuntimeID  string
	CandidateID      *int64
	Personal         bool
	ShareID          int64
	SharedWith       []int64
}

const scriptToolCols = `id, name, description, runtime, input_schema, source, enabled, required_action, created_by, last_test_result, tested_source_hash, last_test_ok, created_at, updated_at, version, packages, tested_runtime_id, candidate_id, personal, COALESCE(share_id,0), shared_with`

func scanScriptTool(row interface{ Scan(...any) error }) (*ScriptTool, error) {
	var st ScriptTool
	if err := row.Scan(&st.ID, &st.Name, &st.Description, &st.Runtime, &st.InputSchema, &st.Source,
		&st.Enabled, &st.RequiredAction, &st.CreatedBy, &st.LastTestResult, &st.TestedSourceHash,
		&st.LastTestOK, &st.CreatedAt, &st.UpdatedAt, &st.Version, &st.Packages, &st.TestedRuntimeID, &st.CandidateID, &st.Personal, &st.ShareID, &st.SharedWith); err != nil {
		return nil, wrapErr(err)
	}
	return &st, nil
}

func (s *Store) CreateScriptTool(ctx context.Context, t ScriptTool) (*ScriptTool, error) {
	if len(t.InputSchema) == 0 {
		t.InputSchema = json.RawMessage(`{}`)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if t.CandidateID != nil {
		var eligible bool
		err = tx.QueryRow(ctx, `SELECT kind='script' AND status='pending' AND scope='global' AND memory_class='durable'
      FROM learning_candidates WHERE id=$1 FOR UPDATE`, *t.CandidateID).Scan(&eligible)
		if err != nil {
			return nil, wrapErr(err)
		}
		if !eligible {
			return nil, ErrConflict
		}
	}
	st, err := scanScriptTool(tx.QueryRow(ctx,
		`INSERT INTO script_tools (name, description, runtime, input_schema, source, enabled, required_action, created_by, packages, candidate_id, personal)
   VALUES ($1, $2, $3, $4, $5, false, $6, $7, COALESCE($8::text[],'{}'), $9, $10)
   RETURNING `+scriptToolCols,
		t.Name, t.Description, t.Runtime, t.InputSchema, t.Source, t.RequiredAction, t.CreatedBy, t.Packages, t.CandidateID, t.Personal))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return st, nil
}

// Any definition change invalidates both the test and any outstanding approval.
func (s *Store) UpdateScriptTool(ctx context.Context, id int64, t ScriptTool) (*ScriptTool, error) {
	updated, err := scanScriptTool(s.pool.QueryRow(ctx,
		`UPDATE script_tools SET
     name = COALESCE(NULLIF($2, ''), name),
     description = COALESCE(NULLIF($3, ''), description),
     runtime = COALESCE(NULLIF($4, ''), runtime),
     input_schema = COALESCE($5, input_schema),
     source = COALESCE(NULLIF($6, ''), source),
     required_action = $7,
     packages = COALESCE($8::text[], packages),
     enabled = false, last_test_result = '', tested_source_hash = '', tested_runtime_id = '', last_test_ok = false,
     version=version+1, updated_at=now()
   WHERE id = $1 AND share_id IS NULL AND version=$9 AND personal=$10 AND (NOT personal OR created_by=$11)
   RETURNING `+scriptToolCols,
		id, t.Name, t.Description, t.Runtime, nullableJSON(t.InputSchema), t.Source, t.RequiredAction, t.Packages, t.Version, t.Personal, t.CreatedBy))
	if err == ErrNotFound {
		return nil, ErrConflict
	}
	return updated, err
}

func (s *Store) SetScriptToolEnabled(ctx context.Context, id, version, reviewerID int64, enabled bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	st, err := scanScriptTool(tx.QueryRow(ctx, `SELECT `+scriptToolCols+` FROM script_tools WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	if st.Personal && st.CreatedBy != reviewerID {
		return ErrNotFound
	}
	if st.ShareID != 0 || st.Version != version || reviewerID <= 0 || enabled && (!st.LastTestOK || st.TestedSourceHash != ScriptToolSourceHash(st.Source) || (st.Runtime != "starlark" && st.TestedRuntimeID == "")) {
		return ErrConflict
	}
	// A proposal is not published when drafted or tested. Serialize first
	// activation against rejection and reclassification of the original item.
	if enabled && st.CandidateID != nil {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM learning_candidates
     WHERE id=$1 AND kind='script' AND scope='global' AND memory_class='durable' FOR UPDATE`, *st.CandidateID).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			}
			return err
		}
		switch status {
		case LearningStatusPending:
			if _, err := tx.Exec(ctx, `UPDATE learning_candidates SET status='published',reviewed_by=$2,reviewed_at=now(),updated_at=now() WHERE id=$1`, *st.CandidateID, reviewerID); err != nil {
				return wrapErr(err)
			}
		case LearningStatusPublished:
		default:
			return ErrConflict
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE script_tools SET enabled=$2,version=version+1,updated_at=now() WHERE id=$1`, id, enabled); err != nil {
		return wrapErr(err)
	}
	return tx.Commit(ctx)
}

// RecordScriptToolTest accepts only the revision seen by the test runner.
// Retesting (even unchanged source) invalidates earlier confirmation requests.
func (s *Store) RecordScriptToolTest(ctx context.Context, tested *ScriptTool, runtimeID, result string, ok bool) (*ScriptTool, error) {
	if tested == nil || tested.Version < 1 {
		return nil, ErrConflict
	}
	st, err := scanScriptTool(s.pool.QueryRow(ctx, `UPDATE script_tools
   SET last_test_result=$3,tested_source_hash=$4,last_test_ok=$5,tested_runtime_id=$6,
       enabled=enabled AND $5 AND tested_runtime_id=$6,version=version+1,updated_at=now()
   WHERE id=$1 AND share_id IS NULL AND version=$2 AND source=$7 AND personal=$8 AND (NOT personal OR created_by=$9) RETURNING `+scriptToolCols,
		tested.ID, tested.Version, result, ScriptToolSourceHash(tested.Source), ok, runtimeID, tested.Source, tested.Personal, tested.CreatedBy))
	if err == ErrNotFound {
		return nil, ErrConflict
	}
	return st, err
}

func ScriptToolSourceHash(source string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

func (s *Store) ScriptToolByID(ctx context.Context, id int64) (*ScriptTool, error) {
	return scanScriptTool(s.pool.QueryRow(ctx, `SELECT `+scriptToolCols+` FROM script_tools WHERE id = $1`, id))
}

func (s *Store) ScriptToolByName(ctx context.Context, name string) (*ScriptTool, error) {
	return scanScriptTool(s.pool.QueryRow(ctx, `SELECT `+scriptToolCols+` FROM script_tools WHERE name = $1`, name))
}

func (s *Store) ListScriptTools(ctx context.Context, enabledOnly bool, limit int) ([]*ScriptTool, error) {
	return s.ListActorScriptTools(ctx, 0, true, enabledOnly, 0, limit)
}

func (s *Store) ScriptToolForEditor(ctx context.Context, id, actorID int64, teamAdmin bool) (*ScriptTool, error) {
	return scanScriptTool(s.pool.QueryRow(ctx, `SELECT `+scriptToolCols+` FROM script_tools WHERE id=$1
		AND ((personal AND created_by=$2) OR (NOT personal AND $3))`, id, actorID, teamAdmin))
}

// EnabledScriptCatalog returns metadata for discovery, never program text or
// test output. Dispatch loads one full definition and checks the pinned version,
// test hash and current permissions before running it.
func (s *Store) EnabledScriptCatalog(ctx context.Context, actorID int64, admin bool, actions []string) ([]ScriptTool, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,name,description,runtime,input_schema,required_action,
		version,tested_source_hash,tested_runtime_id,personal,COALESCE(share_id,0) FROM script_tools
		WHERE enabled AND last_test_ok AND tested_source_hash<>''
		  AND (NOT personal OR created_by=$1)
		  AND (share_id IS NULL OR $1=ANY(shared_with))
		  AND ($2 OR required_action='' OR required_action=ANY($3::text[]))
		ORDER BY id DESC`, actorID, admin, actions)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ScriptTool, error) {
		var t ScriptTool
		err := row.Scan(&t.ID, &t.Name, &t.Description, &t.Runtime, &t.InputSchema, &t.RequiredAction,
			&t.Version, &t.TestedSourceHash, &t.TestedRuntimeID, &t.Personal, &t.ShareID)
		return t, err
	})
}

// ListActorScriptTools scopes the management view before pagination.
func (s *Store) ListActorScriptTools(ctx context.Context, actorID int64, includeTeam, enabledOnly bool, beforeID int64, limit int) ([]*ScriptTool, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+scriptToolCols+` FROM script_tools
		WHERE ((personal AND created_by=$1) OR (NOT personal AND $2))
		  AND (NOT $3 OR enabled) AND ($4::bigint <= 0 OR id < $4)
		ORDER BY id DESC LIMIT $5`, actorID, includeTeam, enabledOnly, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ScriptTool
	for rows.Next() {
		t, err := scanScriptTool(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func nullableJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}
