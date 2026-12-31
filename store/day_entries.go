package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"
)

var ErrDayInput = errors.New("请核对自建待办的来源、标题、时间和操作参数")

type DayEntry struct {
	ID          int64      `json:"id"`
	Revision    int64      `json:"revision"`
	Source      string     `json:"source"`
	ExternalKey string     `json:"external_key,omitempty"`
	Title       string     `json:"title"`
	Note        string     `json:"note,omitempty"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
}

// A source/key pair is immutable. Updates are patches, so a client adjusting
// a date cannot inadvertently erase the user's private note.
type DayChange struct {
	Action        string     `json:"action"`
	ID            int64      `json:"id"`
	Revision      int64      `json:"revision"`
	Source        string     `json:"source"`
	ExternalKey   string     `json:"external_key"`
	Title         *string    `json:"title"`
	Note          *string    `json:"note"`
	Deadline      *time.Time `json:"deadline"`
	ClearDeadline bool       `json:"clear_deadline"`
}

func dayLabel(v string, n int) bool {
	return v != "" && utf8.ValidString(v) && utf8.RuneCountInString(v) <= n && strings.IndexFunc(v, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}) < 0
}

func daySource(name string) string {
	return strings.TrimSpace(norm.NFKC.String(name))
}

const dayEntryCols = `id,revision,source,coalesce(external_key,''),title,note,deadline,closed_at`

func scanDayEntry(row pgx.Row) (DayEntry, error) {
	var e DayEntry
	err := row.Scan(&e.ID, &e.Revision, &e.Source, &e.ExternalKey, &e.Title, &e.Note, &e.Deadline, &e.ClosedAt)
	return e, wrapErr(err)
}

// GetDayEntry also returns completed records. A reconnecting integration
// must distinguish a closed item from one that has never been imported.
func (s *Store) GetDayEntry(ctx context.Context, user, id int64, source, key string) (DayEntry, error) {
	source, key = daySource(source), strings.TrimSpace(key)
	if id < 0 || id > 0 && (source != "" || key != "") || id == 0 && (!dayLabel(source, 32) || !dayLabel(key, 160)) {
		return DayEntry{}, ErrDayInput
	}
	return scanDayEntry(s.pool.QueryRow(ctx, `SELECT `+dayEntryCols+` FROM day_entries
 WHERE user_id=$1 AND EXISTS(SELECT 1 FROM users WHERE id=$1 AND status='active' AND NOT is_worker)
 AND (id=$2 OR ($2=0 AND source=$3 AND external_key=$4))`, user, id, source, key))
}

func (s *Store) SaveDayEntry(ctx context.Context, user int64, d DayChange, requestKey string) (DayEntry, error) {
	var zero DayEntry
	d.Source = daySource(d.Source)
	d.ExternalKey = strings.TrimSpace(d.ExternalKey)
	if d.Title != nil {
		v := strings.TrimSpace(*d.Title)
		if !dayLabel(v, 120) {
			return zero, ErrDayInput
		}
		d.Title = &v
	}
	if d.Note != nil && (!utf8.ValidString(*d.Note) || utf8.RuneCountInString(*d.Note) > 2000 || strings.ContainsRune(*d.Note, 0)) {
		return zero, ErrDayInput
	}
	if d.Deadline != nil {
		v := d.Deadline.UTC().Truncate(time.Microsecond)
		if d.ClearDeadline || v.Year() < 1901 || v.Year() > 9999 {
			return zero, ErrDayInput
		}
		d.Deadline = &v
	}
	edits := d.Title != nil || d.Note != nil || d.Deadline != nil || d.ClearDeadline
	if d.Action == "create" {
		if d.ID != 0 || d.Revision != 0 || d.Title == nil || d.ClearDeadline || d.ExternalKey != "" && (!dayLabel(d.ExternalKey, 160) || d.Source == "") {
			return zero, ErrDayInput
		}
		if d.Source == "" {
			d.Source = "个人"
		}
		if !dayLabel(d.Source, 32) {
			return zero, ErrDayInput
		}
	} else if d.ID < 1 || d.Revision < 1 || d.Source != "" || d.ExternalKey != "" ||
		!(d.Action == "update" && edits || (d.Action == "complete" || d.Action == "reopen") && !edits) {
		return zero, ErrDayInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	// Serialize the user's own imports with edits and account deactivation.
	var actor int64
	err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' AND NOT is_worker FOR NO KEY UPDATE`, user).Scan(&actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrForbidden
	}
	if err != nil {
		return zero, err
	}
	var e DayEntry
	if d.Action == "create" {
		// A duplicate is harmless only if the existing open item is identical.
		// Never overwrite manual edits or resurrect a completed item on resync.
		if d.ExternalKey != "" || requestKey != "" {
			existing, err := scanDayEntry(tx.QueryRow(ctx, `SELECT `+dayEntryCols+` FROM day_entries
     WHERE user_id=$1 AND ((source=$2 AND external_key=$3) OR request_key=nullif($4,''))`, user, d.Source, d.ExternalKey, requestKey))
			if err == nil {
				if existing.Source != d.Source || existing.ExternalKey != d.ExternalKey || existing.ClosedAt != nil || !sameDayContent(existing, d) {
					return zero, ErrConflict
				}
				return existing, tx.Commit(ctx)
			}
			if !errors.Is(err, ErrNotFound) {
				return zero, err
			}
		}
		e, err = scanDayEntry(tx.QueryRow(ctx, `INSERT INTO day_entries(user_id,source,external_key,request_key,title,note,deadline)
   VALUES($1,$2,nullif($3,''),nullif($4,''),$5,coalesce($6,''),$7) RETURNING `+dayEntryCols, user, d.Source, d.ExternalKey, requestKey, d.Title, d.Note, d.Deadline))
	} else {
		old, readErr := scanDayEntry(tx.QueryRow(ctx, `SELECT `+dayEntryCols+` FROM day_entries WHERE user_id=$1 AND id=$2 AND revision=$3`, user, d.ID, d.Revision))
		if errors.Is(readErr, ErrNotFound) {
			return zero, ErrConflict
		}
		if readErr != nil {
			return zero, readErr
		}
		if (old.ClosedAt != nil) != (d.Action == "reopen") {
			return zero, ErrConflict
		}
		if d.Action == "update" && sameDayContent(old, d) {
			return old, tx.Commit(ctx)
		}
		e, err = scanDayEntry(tx.QueryRow(ctx, `UPDATE day_entries SET revision=revision+1,updated_at=now(),
    title=coalesce($4,title),note=coalesce($5,note),deadline=CASE WHEN $6 THEN NULL ELSE coalesce($7,deadline) END,
    closed_at=CASE WHEN $8 THEN now() ELSE NULL END
    WHERE user_id=$1 AND id=$2 AND revision=$3 RETURNING `+dayEntryCols, user, d.ID, d.Revision, d.Title, d.Note, d.ClearDeadline, d.Deadline, d.Action == "complete"))
	}
	if err != nil {
		return zero, err
	}
	return e, tx.Commit(ctx)
}

func sameDayContent(e DayEntry, d DayChange) bool {
	if d.Title != nil && *d.Title != e.Title || d.Note != nil && *d.Note != e.Note {
		return false
	}
	if d.Action == "create" && d.Note == nil && e.Note != "" {
		return false
	}
	if d.Deadline != nil {
		return e.Deadline != nil && d.Deadline.Equal(*e.Deadline)
	}
	if d.Action == "create" {
		return e.Deadline == nil
	}
	return !d.ClearDeadline || e.Deadline == nil
}
