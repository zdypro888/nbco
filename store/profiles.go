package store

import (
	"context"
	"slices"
	"time"
)

// Profile 一条画像条目：author 写在 subject 身上的一段认知。
// subject == author 时是自我介绍。所有权归 author，可见性由被动权限控制。
type Profile struct {
	ID        int64
	SubjectID int64
	AuthorID  int64
	Position  int
	Content   string
	UpdatedAt time.Time
}

// ReplaceProfiles 整体替换 author 写在 subject 身上的画像列表（一个事务）。
func (s *Store) ReplaceProfiles(ctx context.Context, subjectID, authorID int64, contents []string) error {
	_, err := s.ReplaceProfilesIfChanged(ctx, subjectID, authorID, contents)
	return err
}

// ReplaceProfilesIfChanged returns true only after committing a different
// ordered list. Lock the subject first, including when no profiles exist, so
// concurrent replacements compare against the last committed list.
func (s *Store) ReplaceProfilesIfChanged(ctx context.Context, subjectID, authorID int64, contents []string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, subjectID).Scan(&locked); err != nil {
		return false, wrapErr(err)
	}
	var existing []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT content FROM profiles
		WHERE subject_id=$1 AND author_id=$2 ORDER BY position)`, subjectID, authorID).Scan(&existing); err != nil {
		return false, wrapErr(err)
	}
	if slices.Equal(existing, contents) {
		return false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM profiles WHERE subject_id = $1 AND author_id = $2`, subjectID, authorID); err != nil {
		return false, err
	}
	for i, c := range contents {
		if _, err := tx.Exec(ctx,
			`INSERT INTO profiles (subject_id, author_id, position, content) VALUES ($1, $2, $3, $4)`,
			subjectID, authorID, i, c); err != nil {
			return false, wrapErr(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// ProfilesBy 取 author 写在 subject 身上的画像。
func (s *Store) ProfilesBy(ctx context.Context, subjectID, authorID int64) ([]Profile, error) {
	return s.queryProfiles(ctx,
		`SELECT id, subject_id, author_id, position, content, updated_at
		 FROM profiles WHERE subject_id = $1 AND author_id = $2 ORDER BY position`, subjectID, authorID)
}

// ProfilesOn 取 subject 身上全部作者的画像（可见性由调用方按被动权限过滤）。
func (s *Store) ProfilesOn(ctx context.Context, subjectID int64) ([]Profile, error) {
	return s.queryProfiles(ctx,
		`SELECT id, subject_id, author_id, position, content, updated_at
		 FROM profiles WHERE subject_id = $1 ORDER BY author_id, position`, subjectID)
}

func (s *Store) queryProfiles(ctx context.Context, sql string, args ...any) ([]Profile, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ps []Profile
	for rows.Next() {
		var p Profile
		if err := rows.Scan(&p.ID, &p.SubjectID, &p.AuthorID, &p.Position, &p.Content, &p.UpdatedAt); err != nil {
			return nil, err
		}
		ps = append(ps, p)
	}
	return ps, rows.Err()
}
