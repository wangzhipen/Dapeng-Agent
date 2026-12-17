package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// PGStore 把数据存进 PostgreSQL 的 app_records 表。
type PGStore struct {
	db *sql.DB
}

// OpenPG 连接数据库并建表。
func OpenPG(ctx context.Context, dsn string) (*PGStore, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := Migrate(ctx, db, "app", appMigrations); err != nil {
		db.Close()
		return nil, err
	}
	return &PGStore{db: db}, nil
}

func (s *PGStore) Name() string { return "postgres" }
func (s *PGStore) Close() error { return s.db.Close() }

// DB 返回底层连接，供健康检查使用。
func (s *PGStore) DB() *sql.DB { return s.db }

func (s *PGStore) Put(ctx context.Context, kind, ws, id string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO app_records (kind, workspace_id, id, data) VALUES ($1,$2,$3,$4)
		ON CONFLICT (kind, workspace_id, id) DO UPDATE SET data = EXCLUDED.data, updated_at = now()`, kind, ws, id, string(data))
	return err
}

func (s *PGStore) Get(ctx context.Context, kind, ws, id string, v any) error {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM app_records WHERE kind=$1 AND workspace_id=$2 AND id=$3`, kind, ws, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (s *PGStore) List(ctx context.Context, kind, ws string, limit int) ([]Doc, error) {
	q := `SELECT id, data, created_at, updated_at FROM app_records WHERE kind=$1 AND workspace_id=$2 ORDER BY created_at DESC, id DESC`
	args := []any{kind, ws}
	if limit > 0 {
		q += ` LIMIT $3`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Doc
	for rows.Next() {
		var d Doc
		var data []byte
		if err := rows.Scan(&d.ID, &data, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		d.Data = data
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PGStore) Delete(ctx context.Context, kind, ws, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_records WHERE kind=$1 AND workspace_id=$2 AND id=$3`, kind, ws, id)
	return err
}

func (s *PGStore) DeleteWorkspace(ctx context.Context, ws string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_records WHERE workspace_id=$1`, ws)
	return err
}

// DeleteBefore 删除所有工作空间里某类创建时间早于 before 的记录，返回删除条数（数据保留策略用）。
func (s *PGStore) DeleteBefore(ctx context.Context, kind string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM app_records WHERE kind=$1 AND created_at < $2`, kind, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Trim 只保留某类记录最新的 keep 条，用于清理运行记录和审计日志。
func (s *PGStore) Trim(ctx context.Context, kind, ws string, keep int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_records WHERE kind=$1 AND workspace_id=$2 AND id NOT IN (
		SELECT id FROM app_records WHERE kind=$1 AND workspace_id=$2 ORDER BY created_at DESC LIMIT $3)`, kind, ws, keep)
	return err
}
