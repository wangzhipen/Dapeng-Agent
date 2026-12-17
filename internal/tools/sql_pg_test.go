package tools

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestSQLConnectorPostgres 在真实 PostgreSQL 上验证只读 SQL 工具：
// 能看表结构、能查询、超过行数会截断，绕过关键字检查的写操作也会被只读事务挡住。
// 需要 TEST_DATABASE_URL（CI 里有 pgvector 服务），本地没有就跳过。
func TestSQLConnectorPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`DROP TABLE IF EXISTS sqltool_orders`,
		`DROP SEQUENCE IF EXISTS sqltool_seq`,
		`CREATE TABLE sqltool_orders (id text PRIMARY KEY, status text, amount numeric)`,
		`INSERT INTO sqltool_orders VALUES ('SO-1','待付款',120),('SO-2','已发货',80),('SO-3','待付款',45)`,
		`CREATE SEQUENCE sqltool_seq`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Exec(`DROP TABLE IF EXISTS sqltool_orders`)
		db.Exec(`DROP SEQUENCE IF EXISTS sqltool_seq`)
	})

	r := NewRegistry()
	if err := RegisterSQL(r, dsn, 100); err != nil {
		t.Fatal(err)
	}
	small := NewRegistry()
	if err := RegisterSQL(small, dsn, 2); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args map[string]any) (any, error) {
		tool, ok := r.Get(name)
		if !ok {
			t.Fatalf("没有注册 %s", name)
		}
		return tool.Run(ctx, args)
	}

	out, err := run("sql_tables", nil)
	if err != nil || !strings.Contains(toString(out), "sqltool_orders") {
		t.Fatalf("sql_tables：%v %v", err, out)
	}
	out, err = run("sql_query", map[string]any{"sql": `SELECT status, count(*) AS n, sum(amount) AS total FROM sqltool_orders GROUP BY status ORDER BY status`})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["count"] != 2 || !strings.Contains(toString(m["rows"]), "待付款") || !strings.Contains(toString(m["rows"]), "165") {
		t.Fatalf("统计结果不对：%v", m)
	}
	limited, _ := small.Get("sql_query")
	out, _ = limited.Run(ctx, map[string]any{"sql": `SELECT id FROM sqltool_orders`})
	if m := out.(map[string]any); m["truncated"] != true || m["count"] != 2 {
		t.Fatalf("超过行数应截断：%v", m)
	}
	if _, err := run("sql_query", map[string]any{"sql": `DELETE FROM sqltool_orders`}); err == nil {
		t.Fatal("DELETE 应被拒绝")
	}
	// nextval 不在关键字黑名单里，靠只读事务挡住
	if _, err := run("sql_query", map[string]any{"sql": `SELECT nextval('sqltool_seq')`}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("只读事务应拒绝写操作，得到：%v", err)
	}
}

func toString(v any) string { return fmt.Sprint(v) }
