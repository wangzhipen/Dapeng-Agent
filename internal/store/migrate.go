package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"time"
)

// Migration 是一次数据库结构变更。同一个组件内按 Version 递增依次执行，每个版本只执行一次。
// 已经发布的迁移不能修改，只能追加新版本。
type Migration struct {
	Version int
	Name    string
	SQL     []string
}

// Applied 是已经执行过的迁移。
type Applied struct {
	Component string    `json:"component"`
	Version   int       `json:"version"`
	Name      string    `json:"name"`
	AppliedAt time.Time `json:"appliedAt"`
}

// migrateLock 是迁移时使用的 PostgreSQL 会话级咨询锁，多个实例同时启动时只有一个在执行迁移。
const migrateLock = 72_617_340

const createMigrations = `CREATE TABLE IF NOT EXISTS schema_migrations (
	component text NOT NULL,
	version int NOT NULL,
	name text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (component, version))`

// Migrate 对某个组件执行还没执行过的迁移，返回本次执行的版本。每个迁移在一个事务里执行，失败时回滚并停止。
func Migrate(ctx context.Context, db *sql.DB, component string, migrations []Migration) ([]int, error) {
	list := append([]Migration(nil), migrations...)
	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	for i, m := range list {
		if m.Version <= 0 || (i > 0 && list[i-1].Version == m.Version) {
			return nil, fmt.Errorf("迁移 %s 的版本号 %d 无效或重复", component, m.Version)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrateLock); err != nil {
		return nil, fmt.Errorf("获取迁移锁失败: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLock)
	}()
	if _, err := conn.ExecContext(ctx, createMigrations); err != nil {
		return nil, fmt.Errorf("创建 schema_migrations 失败: %w", err)
	}
	done := map[int]bool{}
	rows, err := conn.QueryContext(ctx, `SELECT version FROM schema_migrations WHERE component=$1`, component)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return nil, err
		}
		done[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var ran []int
	for _, m := range list {
		if done[m.Version] {
			continue
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return ran, err
		}
		for _, q := range m.SQL {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				_ = tx.Rollback()
				return ran, fmt.Errorf("执行迁移 %s/%d（%s）失败: %w", component, m.Version, m.Name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (component, version, name) VALUES ($1,$2,$3)`, component, m.Version, m.Name); err != nil {
			_ = tx.Rollback()
			return ran, err
		}
		if err := tx.Commit(); err != nil {
			return ran, err
		}
		slog.Info("已执行数据库迁移", "component", component, "version", m.Version, "name", m.Name)
		ran = append(ran, m.Version)
	}
	return ran, nil
}

// MigrationStatus 返回已经执行过的迁移，按组件和版本排序。
func MigrationStatus(ctx context.Context, db *sql.DB) ([]Applied, error) {
	if _, err := db.ExecContext(ctx, createMigrations); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT component, version, name, applied_at FROM schema_migrations ORDER BY component, version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Applied
	for rows.Next() {
		var a Applied
		if err := rows.Scan(&a.Component, &a.Version, &a.Name, &a.AppliedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// appMigrations 是 app_records 表的迁移。第 1 版和早期版本启动时建的表完全一致，所以老库升级时会直接记为已执行。
var appMigrations = []Migration{
	{1, "app_records", []string{
		`CREATE TABLE IF NOT EXISTS app_records (
			kind text NOT NULL,
			workspace_id text NOT NULL,
			id text NOT NULL,
			data jsonb NOT NULL,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now(),
			PRIMARY KEY (kind, workspace_id, id))`,
		`CREATE INDEX IF NOT EXISTS app_records_recent ON app_records (kind, workspace_id, created_at DESC)`,
	}},
	{2, "app_records 按类型和时间清理的索引", []string{
		`CREATE INDEX IF NOT EXISTS app_records_kind_time ON app_records (kind, created_at)`,
	}},
}
