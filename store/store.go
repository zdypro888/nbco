// Package store 是 PostgreSQL 存储层：连接池、内嵌迁移、各领域的数据访问。
//
// 约定：
//   - 未找到返回 ErrNotFound；唯一冲突返回 ErrConflict；授权来源无效返回
//     ErrForbidden；调用方据此翻译成用户提示。
//   - 所有方法接收 ctx；不持有业务逻辑（权限判定在 perm 包，编排在 tools/chat）。
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// 哨兵错误。
var (
	ErrNotFound  = errors.New("记录不存在")
	ErrConflict  = errors.New("记录已存在")
	ErrForbidden = errors.New("权限不足")
)

// Store 持有连接池。
type Store struct {
	pool            *pgxpool.Pool
	scheduleChanges chan struct{}
	inboxChanges    inboxChanges
}

// Pool 暴露底层连接池，供跨包的健康检查、高级查询与集成测试使用。
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// ParsePostgresConfig uses the same local parser for preflight and startup.
// Malformed connection strings can appear verbatim in parser errors.
func ParsePostgresConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("postgres_dsn 无法解析，请检查连接串、端口及 TLS 参数")
	}
	return cfg, nil
}

// Open 连接数据库并执行迁移。
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := ParsePostgresConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("连接数据库: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("数据库不可达: %w", err)
	}
	s := &Store{pool: pool, scheduleChanges: make(chan struct{}, 1)}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("迁移: %w", err)
	}
	return s, nil
}

// Close 释放连接池。
func (s *Store) Close() { s.pool.Close() }

// Ping 探活数据库连接（SELECT 1）。/healthz 用它区分存活/不存活，让负载均衡器/部署
// 能据实判断——死 200 会让流量继续打到一个 DB 已断的实例。
func (s *Store) Ping(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `SELECT 1`)
	return err
}

func (s *Store) migrate(ctx context.Context) error {
	return s.applyMigrations(ctx, migrationsFS)
}

func (s *Store) applyMigrations(ctx context.Context, files fs.FS) error {
	// Only first boot needs DDL. Concurrent CREATE TABLE IF NOT EXISTS can
	// still race on the underlying PostgreSQL catalog, so serialize bootstrap.
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('nbco:schema:' || current_schema(), 0))`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
				version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`)
			return err
		}); err != nil {
			return err
		}
	}
	// Read the whole ledger, including installations with gaps in the history.
	var versions []string
	if err := s.pool.QueryRow(ctx, `SELECT ARRAY(SELECT version FROM schema_migrations)`).Scan(&versions); err != nil {
		return err
	}
	applied := make(map[string]bool, len(versions))
	for _, version := range versions {
		applied[version] = true
	}
	entries, err := fs.ReadDir(files, "migrations") // fs.ReadDir returns entries in filename order.
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if applied[name] {
			continue
		}
		sql, err := fs.ReadFile(files, "migrations/"+name)
		if err != nil {
			return err
		}
		// The unique version row is both a claim and a receipt. Another
		// process waits for this transaction before skipping the same file.
		// If any statement fails, the claim and all DDL roll back together.
		err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, name)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			_, err = tx.Exec(ctx, string(sql))
			return err
		})
		if err != nil {
			return fmt.Errorf("执行 %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) AppliedMigrations(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// wrapErr 把驱动层错误翻译成哨兵错误。
func wrapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
		return ErrConflict
	}
	return err
}
