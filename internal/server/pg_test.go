package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// freshDB 在 TEST_DATABASE_URL 指向的服务器上建一个临时数据库，测试结束后删除。
// 每个测试用独立的库，账号、知识库、审计日志互不干扰。
func freshDB(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("设置 TEST_DATABASE_URL 后运行 PostgreSQL 测试")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("dapeng_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("创建测试库失败（需要 CREATEDB 权限）：%v", err)
	}
	t.Cleanup(func() {
		db, err := sql.Open("pgx", base)
		if err != nil {
			return
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = db.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// 重启后账号、空间、成员、知识库、审计日志、运行记录都还在。
func TestPGPersistsAcrossRestart(t *testing.T) {
	dsn := freshDB(t)
	dataDir := t.TempDir()
	ts, a := newAccountServerDB(t, dsn, dataDir)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"运维部"}`, 201, &ws)
	root.must("POST", "/api/admin/users", `{"email":"ops@corp.test","password":"init1234","workspace":"`+ws.ID+`","role":"member"}`, 201, nil)
	root.ws = ws.ID
	root.must("POST", "/api/kb/docs", `{"title":"值班手册","source":"ops/oncall.md","text":"夜间告警先看监控大盘，再联系值班负责人。"}`, 201, nil)
	root.must("POST", "/api/chat", `{"question":"夜间告警怎么处理"}`, 200, nil)
	ts.Close()
	a.Close()

	ts2, _ := newAccountServerDB(t, dsn, t.TempDir()) // 换一个空的数据目录，证明数据不在本地文件里
	ops := newBrowser(t, ts2)
	ops.must("POST", "/api/auth/login", `{"email":"ops@corp.test","password":"init1234"}`, 200, nil)
	ops.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"ops123456"}`, 200, nil)
	ops.ws = ws.ID
	var docs struct {
		Documents []struct {
			Source string `json:"source"`
		} `json:"documents"`
	}
	ops.must("GET", "/api/kb/docs", "", 200, &docs)
	if len(docs.Documents) != 1 || docs.Documents[0].Source != "ops/oncall.md" {
		t.Fatalf("重启后运维部知识库：%+v", docs)
	}
	var traces []struct {
		ID string `json:"id"`
	}
	ops.must("GET", "/api/traces", "", 200, &traces)
	if len(traces) == 0 {
		t.Fatal("重启后应能看到运行记录")
	}
	root2 := newBrowser(t, ts2)
	root2.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var audit []struct {
		Action string `json:"action"`
	}
	root2.ws = ws.ID
	root2.must("GET", "/api/audit", "", 200, &audit)
	seen := map[string]bool{}
	for _, e := range audit {
		seen[e.Action] = true
	}
	if !seen["kb.add"] || !seen["workspace.create"] || !seen["member.add"] {
		t.Fatalf("重启后审计日志：%+v", audit)
	}
}
