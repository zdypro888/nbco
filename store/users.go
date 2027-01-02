package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// 用户状态。
const (
	UserActive   = "active"
	UserDisabled = "disabled"
)

// User 一名成员。Info 是动态字段值（字段定义见 info_fields）。
// IsWorker 为真表示这是一个 AI 员工（client 驱动 CLI 执行任务），OwnerID 是其监护人。
type User struct {
	ID             int64
	Name           string
	Info           map[string]string
	Status         string
	IsSuperadmin   bool
	IsWorker       bool
	OwnerID        *int64
	WorkerLastSeen *time.Time
	CreatedAt      time.Time
}

// Identity 一条 IM 身份绑定。ChatRef 是该渠道的通知投递地址。
type Identity struct {
	Provider   string
	ExternalID string
	UserID     int64
	ChatRef    string
}

const userCols = `id, name, info, status, is_superadmin, is_worker, owner_id, worker_last_seen, created_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var info []byte
	if err := row.Scan(&u.ID, &u.Name, &info, &u.Status, &u.IsSuperadmin,
		&u.IsWorker, &u.OwnerID, &u.WorkerLastSeen, &u.CreatedAt); err != nil {
		return nil, wrapErr(err)
	}
	if err := json.Unmarshal(info, &u.Info); err != nil {
		return nil, err
	}
	return &u, nil
}

// HasSuperadmin 系统中是否已有活跃超管。
func (s *Store) HasSuperadmin(ctx context.Context) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE is_superadmin AND status = 'active')`).Scan(&exists)
	return exists, err
}

// bootstrapLockKey /superadmin 引导的事务咨询锁（防两人同时抢首任超管）。
const bootstrapLockKey = 7767001

// BootstrapSuperadmin 首任超管引导：系统尚无活跃超管时，把发起者建为超管并绑定身份；
// 已有超管返回 ErrConflict。
func (s *Store) BootstrapSuperadmin(ctx context.Context, name string, ident Identity) (*User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockNoSuperadmin(ctx, tx); err != nil {
		return nil, err
	}
	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (name, is_superadmin) VALUES ($1, TRUE) RETURNING `+userCols, name))
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO identities (provider, external_id, user_id, chat_ref) VALUES ($1, $2, $3, $4)`,
		ident.Provider, ident.ExternalID, u.ID, ident.ChatRef); err != nil {
		return nil, wrapErr(err)
	}
	return u, tx.Commit(ctx)
}

// BootstrapSuperadminWithAPIToken 首任超管 HTTP 引导：系统无活跃超管时创建首任超管，
// 并在同一事务里签发首个 API token；已有超管返回 ErrConflict。
func (s *Store) BootstrapSuperadminWithAPIToken(ctx context.Context, name string, ident Identity) (*User, string, error) {
	plain, err := randomHex(24)
	if err != nil {
		return nil, "", err
	}
	return s.BootstrapSuperadminWithAPITokenCandidate(ctx, name, ident, plain)
}

// BootstrapSuperadminWithAPITokenCandidate lets the unauthenticated bootstrap
// client persist its token before crossing the one-time initialization
// boundary. A retry with the same identity and token returns the original user;
// changed input or any unrelated existing superadmin remains a conflict.
func (s *Store) BootstrapSuperadminWithAPITokenCandidate(ctx context.Context, name string, ident Identity, plain string) (*User, string, error) {
	decoded, err := hex.DecodeString(strings.TrimSpace(plain))
	if err != nil || len(decoded) != 24 {
		return nil, "", ErrConflict
	}
	plain = strings.TrimSpace(plain)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, bootstrapLockKey); err != nil {
		return nil, "", err
	}

	existing, existingErr := scanUser(tx.QueryRow(ctx,
		`SELECT u.id, u.name, u.info, u.status, u.is_superadmin, u.is_worker,
		        u.owner_id, u.worker_last_seen, u.created_at
		   FROM users u
		   JOIN identities i ON i.user_id=u.id
		   JOIN api_tokens t ON t.user_id=u.id
		  WHERE i.provider=$1 AND i.external_id=$2 AND t.token_hash=$3`,
		ident.Provider, ident.ExternalID, hashToken(plain)))
	if existingErr == nil {
		if existing.Name != name || existing.Status != UserActive || !existing.IsSuperadmin || existing.IsWorker {
			return nil, "", ErrConflict
		}
		return existing, plain, tx.Commit(ctx)
	}
	if existingErr != ErrNotFound {
		return nil, "", existingErr
	}
	var hasSuperadmin bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE is_superadmin AND status='active')`).Scan(&hasSuperadmin); err != nil {
		return nil, "", err
	}
	if hasSuperadmin {
		return nil, "", ErrConflict
	}
	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (name, is_superadmin) VALUES ($1, TRUE) RETURNING `+userCols, name))
	if err != nil {
		return nil, "", err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO identities (provider, external_id, user_id, chat_ref) VALUES ($1, $2, $3, $4)`,
		ident.Provider, ident.ExternalID, u.ID, ident.ChatRef); err != nil {
		return nil, "", wrapErr(err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO api_tokens (token_hash, user_id) VALUES ($1, $2)`, hashToken(plain), u.ID); err != nil {
		return nil, "", wrapErr(err)
	}
	return u, plain, tx.Commit(ctx)
}

// PromoteFirstSuperadmin 已绑定用户的首任超管引导：无活跃超管时晋升该用户；
// 已有超管返回 ErrConflict。
func (s *Store) PromoteFirstSuperadmin(ctx context.Context, userID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockNoSuperadmin(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET is_superadmin = TRUE, updated_at = now() WHERE id = $1`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockNoSuperadmin 取事务咨询锁并确认当前没有活跃超管（有则 ErrConflict）。
func lockNoSuperadmin(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, bootstrapLockKey); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE is_superadmin AND status = 'active')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	return nil
}

// CreateUser 建用户并绑定身份（一个事务）。
func (s *Store) CreateUser(ctx context.Context, name string, superadmin bool, ident Identity) (*User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row := tx.QueryRow(ctx,
		`INSERT INTO users (name, is_superadmin) VALUES ($1, $2) RETURNING `+userCols, name, superadmin)
	u, err := scanUser(row)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO identities (provider, external_id, user_id, chat_ref) VALUES ($1, $2, $3, $4)`,
		ident.Provider, ident.ExternalID, u.ID, ident.ChatRef); err != nil {
		return nil, wrapErr(err)
	}
	return u, tx.Commit(ctx)
}

// UserByID 按内部 ID 取用户。
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

// UserByIdentity 按 IM 身份取用户。
func (s *Store) UserByIdentity(ctx context.Context, provider, externalID string) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx,
		`SELECT `+userCols+` FROM users u JOIN identities i ON i.user_id = u.id
		 WHERE i.provider = $1 AND i.external_id = $2`, provider, externalID))
}

func (s *Store) IdentityOfUser(ctx context.Context, userID int64, provider string) (*Identity, error) {
	var ident Identity
	err := s.pool.QueryRow(ctx,
		`SELECT provider, external_id, user_id, chat_ref FROM identities WHERE user_id = $1 AND provider = $2`,
		userID, provider).Scan(&ident.Provider, &ident.ExternalID, &ident.UserID, &ident.ChatRef)
	if err != nil {
		return nil, wrapErr(err)
	}
	return &ident, nil
}

// ListUsers 列出全部用户（含停用，调用方自行过滤展示）。
func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	return s.queryUsers(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
}

// ActiveHumanAdmins returns only potential maintenance recipients. Periodic
// checks must not reload every employee's profile on each scheduler tick.
func (s *Store) ActiveHumanAdmins(ctx context.Context) ([]*User, error) {
	return s.queryUsers(ctx, `SELECT `+userCols+` FROM users
		WHERE is_superadmin AND NOT is_worker AND status='active' ORDER BY id`)
}

func (s *Store) queryUsers(ctx context.Context, query string, args ...any) ([]*User, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// UpdateUserName 改名。
func (s *Store) UpdateUserName(ctx context.Context, id int64, name string) error {
	return s.execOne(ctx, `UPDATE users SET name = $2, updated_at = now() WHERE id = $1`, id, name)
}

// UpdateUserInfo 合并动态字段值（value 为空串表示删除该字段值）。
// 原子 JSONB 合并（info || sets - deletes）：单条 UPDATE 内读旧值并合并，
// 避免旧的 read-modify-write 整列覆写——两个并发调用改同一用户不同字段时后者会静默丢失前者的改动。
func (s *Store) UpdateUserInfo(ctx context.Context, id int64, kv map[string]string) error {
	return s.UpdateProfile(ctx, id, "", kv)
}

// UpdateProfile commits the validated per-person write and its collection
// progress together. A clear never creates a field definition.
func (s *Store) UpdateProfile(ctx context.Context, id int64, name string, kv map[string]string) error {
	sets := map[string]string{}
	keys, dels := make([]string, 0, len(kv)), []string{}
	for key, v := range kv {
		if v == "" {
			dels = append(dels, key)
			continue
		}
		keys = append(keys, key)
		sets[key] = v
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureInfoFields(ctx, tx, keys); err != nil {
			return err
		}
		if name != "" || len(kv) > 0 {
			tag, err := tx.Exec(ctx, `UPDATE users SET name=coalesce(nullif($2::text,''),name),
				info=(coalesce(info,'{}'::jsonb) || $3::jsonb) - $4::text[], updated_at=now()
				WHERE id=$1`, id, name, sets, dels)
			if err != nil {
				return wrapErr(err)
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}
		if len(kv) == 0 && name != "" {
			return nil
		}
		_, err := refreshCampaignTargets(ctx, tx, 0, id)
		return err
	})
}

// SetUserStatus suspends or resumes an identity. Serialize the state change
// with permission graph mutations so a grant cannot pass its live-issuer check
// concurrently with disable and later revive as an unexpected dormant edge.
func (s *Store) SetUserStatus(ctx context.Context, id int64, status string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, permissionGraphLock); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, id, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// ChatRef 取用户在某渠道的通知投递地址。
func (s *Store) ChatRef(ctx context.Context, userID int64, provider string) (string, error) {
	var ref string
	err := s.pool.QueryRow(ctx,
		`SELECT chat_ref FROM identities WHERE user_id = $1 AND provider = $2`, userID, provider).Scan(&ref)
	return ref, wrapErr(err)
}

// --- 动态字段定义 ---

// AddInfoField 添加字段定义。
func (s *Store) AddInfoField(ctx context.Context, name string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO info_fields (name) VALUES ($1)`, name)
	return wrapErr(err)
}

// EnsureInfoFields 幂等补齐字段定义。字段值来自已通过权限校验的资料更新工具；
// 这里不做业务判断，只保证动态字段表能承载新字段。
func (s *Store) EnsureInfoFields(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return ensureInfoFields(ctx, tx, names) })
}

func ensureInfoFields(ctx context.Context, tx pgx.Tx, names []string) error {
	if len(names) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO info_fields (name)
		SELECT DISTINCT btrim(n) FROM unnest($1::text[]) n WHERE btrim(n)<>'' ORDER BY 1
		ON CONFLICT DO NOTHING`, names)
	return wrapErr(err)
}

// RemoveInfoField 移除字段定义（不清除已有值，历史保留）。
func (s *Store) RemoveInfoField(ctx context.Context, name string) error {
	return s.execOne(ctx, `DELETE FROM info_fields WHERE name = $1`, name)
}

// ListInfoFields 列出字段定义。
func (s *Store) ListInfoFields(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM info_fields ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// execOne 执行必须恰好影响一行的语句；零行视为 ErrNotFound。
func (s *Store) execOne(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err != nil {
		return wrapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UserNamesByID loads display labels only, including deactivated users referenced by history.
func (s *Store) UserNamesByID(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}
