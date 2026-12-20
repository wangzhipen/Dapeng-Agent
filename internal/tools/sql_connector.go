package tools

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

var (
	reSQLStart   = regexp.MustCompile(`(?is)^\s*(select|with)\b`)
	reSQLForbid  = regexp.MustCompile(`(?is)\b(insert|update|delete|drop|alter|create|truncate|grant|revoke|copy|vacuum|call|do|lock|set|reset|pg_sleep|pg_read_file|lo_import|dblink)\b`)
	reSQLComment = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
)

// CheckReadOnlySQL 只允许单条 SELECT / WITH 查询。真正的保护是只读事务 + 只读账号，这里是第一道防线。
func CheckReadOnlySQL(q string) error {
	q = reSQLComment.ReplaceAllString(q, " ")
	q = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(q), ";"))
	if strings.Contains(q, ";") {
		return errors.New("只允许单条查询")
	}
	if !reSQLStart.MatchString(q) {
		return errors.New("只允许 SELECT / WITH 查询")
	}
	if m := reSQLForbid.FindString(q); m != "" {
		return fmt.Errorf("查询中包含不允许的关键字 %q", m)
	}
	return nil
}

// RegisterSQL 注册只读 SQL 工具：sql_tables（看表结构）和 sql_query（只读查询）。
// 建议使用只有 SELECT 权限的数据库账号；查询在 READ ONLY 事务中执行，并限制超时和行数。
func RegisterSQL(r *Registry, dsn string, maxRows int) error {
	_, err := RegisterSQLWithCloser(r, dsn, maxRows)
	return err
}

// RegisterSQLWithCloser 与 RegisterSQL 相同，同时返回关闭数据库连接池的函数，供热重载与服务退出时释放连接。
func RegisterSQLWithCloser(r *Registry, dsn string, maxRows int) (func() error, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if maxRows <= 0 {
		maxRows = 100
	}
	query := func(ctx context.Context, q string, args ...any) ([]map[string]any, bool, error) {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, false, err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '5s'`); err != nil {
			return nil, false, err
		}
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, false, err
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		var out []map[string]any
		truncated := false
		for rows.Next() {
			if len(out) >= maxRows {
				truncated = true
				break
			}
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, false, err
			}
			row := map[string]any{}
			for i, c := range cols {
				if b, ok := vals[i].([]byte); ok {
					row[c] = string(b)
				} else {
					row[c] = vals[i]
				}
			}
			out = append(out, row)
		}
		return out, truncated, rows.Err()
	}
	if err := r.Register(&Tool{
		Spec: llm.ToolSpec{Name: "sql_tables", Description: "列出业务数据库中的表和字段，写 SQL 之前先看表结构。", Parameters: Schema(nil, map[string]map[string]any{})},
		Risk: RiskRead, Connector: "sql",
		Run: func(ctx context.Context, _ map[string]any) (any, error) {
			rows, truncated, err := query(ctx, `SELECT table_name, string_agg(column_name || ' ' || data_type, ', ' ORDER BY ordinal_position) AS columns
				FROM information_schema.columns WHERE table_schema = 'public' GROUP BY table_name ORDER BY table_name`)
			return map[string]any{"tables": rows, "truncated": truncated}, err
		},
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := r.Register(&Tool{
		Spec: llm.ToolSpec{
			Name:        "sql_query",
			Description: fmt.Sprintf("在业务数据库上执行只读 SQL（PostgreSQL 语法，只能 SELECT/WITH，最多返回 %d 行）。用于统计、报表类问题。", maxRows),
			Parameters: Schema([]string{"sql"}, map[string]map[string]any{
				"sql": {"type": "string", "description": "单条 SELECT 语句"},
			}),
		},
		Risk: RiskRead, Connector: "sql",
		Run: func(ctx context.Context, args map[string]any) (any, error) {
			q, _ := args["sql"].(string)
			if err := CheckReadOnlySQL(q); err != nil {
				return nil, err
			}
			rows, truncated, err := query(ctx, q)
			if err != nil {
				return nil, err
			}
			return map[string]any{"rows": rows, "count": len(rows), "truncated": truncated}, nil
		},
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db.Close, nil
}
