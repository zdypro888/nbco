package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// These are the only fields that cross from a personal tool into a review.
// Never serialize ScriptTool here: in particular its last run may include personal data.
type ScriptSnapshot struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Runtime     string          `json:"runtime"`
	Schema      json.RawMessage `json:"schema"`
	Source      string          `json:"source"`
	Packages    []string        `json:"packages"`
}

func ShareDefinition(st *ScriptTool) ScriptSnapshot {
	local := strings.TrimPrefix(st.Name, fmt.Sprintf("my_%d_", st.CreatedBy))
	name := fmt.Sprintf("team_%d_%s", st.ID, local)
	return ScriptSnapshot{Name: name[:min(64, len(name))], Description: st.Description,
		Runtime: st.Runtime, Schema: st.InputSchema, Source: st.Source, Packages: st.Packages}
}

type ScriptExample struct {
	Args     json.RawMessage `json:"args"`
	Sample   string          `json:"sample,omitempty"`
	Expected string          `json:"expected"`
}

type ScriptShareRow struct {
	ID        int64     `json:"id"`
	AuthorID  int64     `json:"author_id"`
	Author    string    `json:"author"`
	ScriptID  int64     `json:"script_id"`
	Version   int64     `json:"version"`
	Revision  int64     `json:"revision"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}
type ScriptShare struct {
	ScriptShareRow
	Snapshot      ScriptSnapshot  `json:"definition"`
	Example       ScriptExample   `json:"example"`
	Prior         *ScriptSnapshot `json:"prior,omitempty"`
	Members       []int64         `json:"members,omitempty"`
	Note          string          `json:"note,omitempty"`
	TestedRuntime string          `json:"-"`
	Current       bool            `json:"current"`
}
type ScriptRecipient struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

const eligibleScriptActor = `u.status='active' AND NOT u.is_worker AND (u.is_superadmin OR EXISTS (
    SELECT 1 FROM effective_active e WHERE e.user_id=u.id AND e.action='use_toolbox' AND e.target='_all'))`

func (s *Store) ScriptRecipients(ctx context.Context, admin int64) ([]ScriptRecipient, error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT u.id,u.name FROM users u WHERE `+eligibleScriptActor+` AND EXISTS (
          SELECT 1 FROM users WHERE id=$1 AND is_superadmin AND status='active' AND NOT is_worker)
        ORDER BY u.name,u.id`, admin)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ScriptRecipient])
}

// Always validate a review against the live account and the exact revision
// the author saw. A private edit never silently changes the submitted copy.
func (s *Store) SubmitScriptShare(ctx context.Context, actor, id, version int64, runtimeID string, example ScriptExample) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	st, err := scanScriptTool(tx.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT `+scriptToolCols+` FROM script_tools WHERE id=$1 AND created_by=$2 AND personal
        AND EXISTS(SELECT 1 FROM users u WHERE u.id=$2 AND `+eligibleScriptActor+`) FOR UPDATE`, id, actor))
	if err != nil {
		return 0, err
	}
	if st.Version != version || runtimeID == "" || st.TestedRuntimeID != runtimeID || !st.LastTestOK ||
		st.TestedSourceHash != ScriptToolSourceHash(st.Source) || len(example.Args) == 0 || strings.TrimSpace(example.Expected) == "" {
		return 0, ErrConflict
	}
	var share int64
	err = tx.QueryRow(ctx, `INSERT INTO script_shares (script_id,author_id,source_version,snapshot,example)
        VALUES ($1,$2,$3,$4,$5) RETURNING id`, id, actor, version, ShareDefinition(st), example).Scan(&share)
	if err != nil {
		return 0, wrapErr(err)
	}
	return share, tx.Commit(ctx)
}

const scriptShareFields = `r.id,r.author_id,a.name,r.script_id,r.source_version,r.revision,
    r.snapshot->>'name',r.status,r.updated_at`
const scriptShareScope = ` FROM script_shares r JOIN users a ON a.id=r.author_id
    JOIN users u ON u.id=$1 AND (u.id=r.author_id OR u.is_superadmin) AND ` + eligibleScriptActor

func (s *Store) ScriptShares(ctx context.Context, actor, before int64, pending bool) ([]ScriptShareRow, error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT `+scriptShareFields+scriptShareScope+`
        WHERE ($2::bigint=0 OR r.id<$2) AND (NOT $3 OR r.status IN ('pending','tested'))
        ORDER BY r.id DESC LIMIT 21`, actor, before, pending)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ScriptShareRow])
}

func (s *Store) ScriptShare(ctx context.Context, actor, id int64) (*ScriptShare, error) {
	var r ScriptShare
	err := s.pool.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT `+scriptShareFields+`,r.snapshot,r.example,r.note,r.tested_runtime,
        CASE WHEN u.is_superadmin THEN r.members ELSE '{}'::bigint[] END,
        (SELECT p.snapshot FROM script_shares p WHERE p.script_id=r.script_id AND p.id<r.id
            AND p.status IN ('published','stopped','superseded') ORDER BY p.id DESC LIMIT 1),
        EXISTS(SELECT 1 FROM script_tools t WHERE t.id=r.script_id AND t.version=r.source_version)
        `+scriptShareScope+` WHERE r.id=$2`, actor, id).Scan(&r.ID, &r.AuthorID, &r.Author, &r.ScriptID, &r.Version,
		&r.Revision, &r.Name, &r.Status, &r.UpdatedAt, &r.Snapshot, &r.Example, &r.Note, &r.TestedRuntime, &r.Members, &r.Prior, &r.Current)
	if err != nil {
		return nil, wrapErr(err)
	}
	return &r, nil
}

type ScriptReview struct {
	Revision  int64   `json:"revision"`
	Action    string  `json:"action"`
	Members   []int64 `json:"members,omitempty"`
	Note      string  `json:"note,omitempty"`
	Confirmed bool    `json:"confirmed"`
	// Only populated after an isolated run, never accepted from a client.
	RuntimeID string `json:"-"`
}

func (s *Store) ReviewScriptShare(ctx context.Context, actor, id int64, d ScriptReview) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var owner, script, version, revision int64
	var status, tested string
	var admin bool
	var snap ScriptSnapshot
	err = tx.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT r.author_id,r.script_id,r.source_version,r.revision,r.status,r.tested_runtime,r.snapshot,u.is_superadmin
        `+scriptShareScope+` WHERE r.id=$2 FOR UPDATE OF r FOR SHARE OF u`, actor, id).
		Scan(&owner, &script, &version, &revision, &status, &tested, &snap, &admin)
	if err != nil {
		return wrapErr(err)
	}
	if d.Revision != revision {
		return ErrConflict
	}
	if !admin && d.Action != "withdraw" || d.Action == "withdraw" && actor != owner {
		return ErrForbidden
	}
	if status == "published" && d.Action == "stop" && d.Confirmed {
		tag, err := tx.Exec(ctx, `UPDATE script_tools SET enabled=false,version=version+1,updated_at=now()
            WHERE share_id=$1 AND enabled`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE script_shares SET status='stopped',revision=revision+1,reviewed_by=$2,updated_at=now() WHERE id=$1`, id, actor)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if status != "pending" && status != "tested" {
		return ErrConflict
	}
	switch d.Action {
	case "reject", "withdraw":
		next := "withdrawn"
		if d.Action == "reject" {
			if strings.TrimSpace(d.Note) == "" {
				return ErrConflict
			}
			next = "rejected"
		}
		_, err = tx.Exec(ctx, `UPDATE script_shares SET status=$2,note=$3,reviewed_by=$4,revision=revision+1,updated_at=now() WHERE id=$1`, id, next, d.Note, actor)
	case "test", "failed", "publish":
		// Recheck after slow container I/O, and again at activation.
		if d.RuntimeID == "" || !d.Confirmed {
			return ErrConflict
		}
		st, readErr := scanScriptTool(tx.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
            SELECT `+scriptToolCols+` FROM script_tools WHERE personal AND id=$1 AND created_by=$2
            AND EXISTS(SELECT 1 FROM users u WHERE u.id=$2 AND `+eligibleScriptActor+`) FOR SHARE`, script, owner))
		if readErr != nil {
			if errors.Is(readErr, ErrNotFound) {
				return ErrConflict
			}
			return readErr
		}
		if st.Version != version || !st.LastTestOK || st.TestedSourceHash != ScriptToolSourceHash(snap.Source) ||
			st.TestedRuntimeID != d.RuntimeID {
			return ErrConflict
		}
		if d.Action == "publish" {
			if status != "tested" || d.RuntimeID != tested {
				return ErrConflict
			}
			err = publishScriptShare(ctx, tx, id, script, actor, snap, d)
		} else {
			next := "tested"
			if d.Action == "failed" {
				next = "pending"
				d.RuntimeID = ""
			}
			_, err = tx.Exec(ctx, `UPDATE script_shares SET status=$2,tested_runtime=$3,tested_by=$4,revision=revision+1,updated_at=now()
                WHERE id=$1`, id, next, d.RuntimeID, actor)
		}
	default:
		return ErrConflict
	}
	if err != nil {
		return wrapErr(err)
	}
	return tx.Commit(ctx)
}

// Replace a prior release only after testing, human confirmation and member checks.
// Keep the registry ID stable and invalidate in-flight handlers with a version bump.
func publishScriptShare(ctx context.Context, tx pgx.Tx, id, script, actor int64, snap ScriptSnapshot, d ScriptReview) error {
	if len(d.Members) < 1 || len(d.Members) > 200 {
		return ErrForbidden
	}
	var n int
	err := tx.QueryRow(ctx, `WITH RECURSIVE `+effectiveActiveGrantsCTE+`
        SELECT COUNT(*) FROM users u WHERE u.id=ANY($1) AND `+eligibleScriptActor, d.Members).Scan(&n)
	if err != nil {
		return err
	}
	if n != len(d.Members) {
		return ErrForbidden
	}
	var previous int64
	err = tx.QueryRow(ctx, `UPDATE script_shares SET status='superseded',revision=revision+1,updated_at=now()
        WHERE script_id=$1 AND status IN ('published','stopped') RETURNING id`, script).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	args := []any{snap.Name, snap.Description, snap.Runtime, snap.Schema, snap.Source, actor, snap.Packages,
		ScriptToolSourceHash(snap.Source), d.RuntimeID, id, d.Members}
	if previous == 0 {
		_, err = tx.Exec(ctx, `INSERT INTO script_tools(name,description,runtime,input_schema,source,created_by,packages,
            tested_source_hash,tested_runtime_id,share_id,shared_with,required_action,enabled,last_test_ok)
            VALUES ($1,$2,$3,$4,$5,$6,COALESCE($7::text[],'{}'),$8,$9,$10,$11,'use_toolbox',true,true)`, args...)
	} else {
		tag, updateErr := tx.Exec(ctx, `UPDATE script_tools SET name=$1,description=$2,runtime=$3,input_schema=$4,
            source=$5,created_by=$6,packages=COALESCE($7::text[],'{}'),tested_source_hash=$8,tested_runtime_id=$9,
            share_id=$10,shared_with=$11,enabled=true,last_test_ok=true,version=version+1,updated_at=now()
            WHERE share_id=$12`, append(args, previous)...)
		if updateErr != nil {
			return updateErr
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE script_shares SET status='published',members=$2,reviewed_by=$3,
        revision=revision+1,updated_at=now() WHERE id=$1`, id, d.Members, actor)
	return err
}
