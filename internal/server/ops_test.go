package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/backup"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestRateLimitChat(t *testing.T) {
	ts, _ := newAccountServerWith(t, "", t.TempDir(), func(c *app.Config) { c.Ops.RateChat = 2; c.Ops.RateAPI = 1000 })
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	b.must("POST", "/api/chat", `{"question":"报销多少钱以内不用审批"}`, 200, nil)
	b.must("POST", "/api/chat", `{"question":"报销多少钱以内不用审批"}`, 200, nil)

	r, _ := http.NewRequest("POST", ts.URL+"/api/chat", strings.NewReader(`{"question":"再问一次"}`))
	r.Header.Set(ClientHeader, "web")
	resp, err := b.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("第三次对话应该被限流：%d %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	// 其他接口不受对话限额影响
	b.must("GET", "/api/kb/docs", "", 200, nil)
}

func TestRateLimitSystemTokenExempt(t *testing.T) {
	ts, _ := newAccountServerWith(t, "", t.TempDir(), func(c *app.Config) { c.Ops.RateAPI = 1; c.AuthToken = "sys-token" })
	for i := 0; i < 5; i++ {
		if code, body := do(t, "GET", ts.URL+"/api/kb/docs", "sys-token", ""); code != 200 {
			t.Fatalf("系统令牌不应被限流：%d %s", code, body)
		}
	}
}

func TestRateLimitLogin(t *testing.T) {
	ts, _ := newAccountServerWith(t, "", t.TempDir(), func(c *app.Config) { c.Ops.RateLogin = 3 })
	b := newBrowser(t, ts)
	for i := 0; i < 3; i++ {
		b.must("POST", "/api/auth/login", `{"email":"nobody@corp.test","password":"wrong-pass1"}`, 401, nil)
	}
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 429, nil)
}

func TestLimiterRefill(t *testing.T) {
	l := newLimiter()
	now := time.Now()
	for i := 0; i < 60; i++ {
		if ok, _ := l.take("k", 60, now); !ok {
			t.Fatalf("第 %d 个请求不应被限流", i+1)
		}
	}
	ok, wait := l.take("k", 60, now)
	if ok || wait <= 0 || wait > time.Second {
		t.Fatalf("超出后应等待约 1 秒：%v %v", ok, wait)
	}
	if ok, _ := l.take("k", 60, now.Add(1100*time.Millisecond)); !ok {
		t.Fatal("一秒后应补充一个令牌")
	}
	if ok, _ := l.take("other", 0, now); !ok {
		t.Fatal("限额为 0 表示不限")
	}
}

func TestMetricsAndReady(t *testing.T) {
	ts, _ := newAccountServerWith(t, "", t.TempDir(), func(c *app.Config) { c.Ops.MetricsToken = "m-token" })
	if code, _ := do(t, "GET", ts.URL+"/metrics", "", ""); code != 401 {
		t.Fatalf("没有令牌应返回 401，得到 %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/metrics", "wrong", ""); code != 401 {
		t.Fatalf("错误令牌应返回 401，得到 %d", code)
	}
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	b.must("POST", "/api/chat", `{"question":"报销多少钱以内不用审批"}`, 200, nil)
	b.must("GET", "/api/kb/docs/nope/chunks", "", 404, nil)

	code, body := do(t, "GET", ts.URL+"/metrics", "m-token", "")
	if code != 200 {
		t.Fatalf("/metrics：%d %s", code, body)
	}
	for _, want := range []string{
		`dapeng_up 1`,
		`dapeng_db_up 1`,
		`dapeng_http_requests_total{method="POST",route="/api/chat",code="200"} 1`,
		`dapeng_http_requests_total{method="GET",route="/api/kb/docs/{id}/chunks",code="404"} 1`,
		`dapeng_http_request_duration_seconds_count{route="/api/chat"} 1`,
		`dapeng_runs_total{kind="chat",status="done"}`,
		`dapeng_llm_tokens_total{kind="chat"}`,
		`dapeng_build_info{version=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics 里没有 %q", want)
		}
	}
	if strings.Contains(body, "nope") {
		t.Error("指标标签里不应出现请求里的具体路径参数")
	}
	if code, body := do(t, "GET", ts.URL+"/readyz", "", ""); code != 200 || !strings.Contains(body, "ready") {
		t.Fatalf("/readyz：%d %s", code, body)
	}
}

func TestMetricsDisabledWithoutToken(t *testing.T) {
	ts, _ := newAccountServer(t)
	if code, _ := do(t, "GET", ts.URL+"/metrics", "", ""); code != 404 {
		t.Fatalf("没有设置令牌时 /metrics 不开放，得到 %d", code)
	}
}

func TestOpsRequiresSuperAdmin(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.must("POST", "/api/admin/users", `{"email":"u@corp.test","password":"init1234","workspace":"default","role":"admin"}`, 201, nil)
	var st app.OpsStatus
	root.must("GET", "/api/admin/ops", "", 200, &st)
	if st.Storage != "file" || st.Version == "" {
		t.Fatalf("运维状态：%+v", st)
	}
	root.must("POST", "/api/admin/ops/backup", "", 400, nil) // 文件模式没有数据库可备份
	root.must("POST", "/api/admin/ops/prune", "", 400, nil)  // 没设置保留天数

	u := newBrowser(t, ts)
	u.must("POST", "/api/auth/login", `{"email":"u@corp.test","password":"init1234"}`, 200, nil)
	u.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"user123456"}`, 200, nil)
	u.must("GET", "/api/admin/ops", "", 403, nil)
}

func TestRetentionFileStore(t *testing.T) {
	ts, a := newAccountServerWith(t, "", t.TempDir(), func(c *app.Config) { c.Ops.RetentionDays = 30 })
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	b.must("POST", "/api/chat", `{"question":"报销多少钱以内不用审批"}`, 200, nil)
	if n := len(a.Traces.Recent(0, "")); n != 1 {
		t.Fatalf("应有 1 条运行记录，实际 %d", n)
	}
	res := a.Prune(context.Background()) // 刚产生的记录不会被清理
	if res.Error != "" || res.Deleted["trace"] != 0 || len(a.Traces.Recent(0, "")) != 1 {
		t.Fatalf("不该删除新记录：%+v", res)
	}
	if n := a.Traces.Prune(time.Now().Add(time.Minute)); n != 1 {
		t.Fatalf("内存里应清掉 1 条，实际 %d", n)
	}
}

// 备份 → 恢复到另一个空库 → 用恢复后的库启动服务，账号、空间、知识库、审计都在。
func TestPGBackupRestore(t *testing.T) {
	src := freshDB(t)
	dir := t.TempDir()
	ts, a := newAccountServerWith(t, src, t.TempDir(), func(c *app.Config) {
		c.Ops.BackupDir, c.Ops.BackupKeep, c.Ops.RetentionDays, c.Ops.AuditRetentionDays = dir, 2, 30, 365
	})
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"财务部"}`, 201, &ws)
	root.ws = ws.ID
	root.must("POST", "/api/kb/docs", `{"title":"差旅标准","source":"fin/travel.md","text":"一线城市住宿每晚不超过 600 元。"}`, 201, nil)
	root.must("POST", "/api/chat", `{"question":"住宿标准是多少"}`, 200, nil)
	root.ws = ""

	var st app.OpsStatus
	root.must("GET", "/api/admin/ops", "", 200, &st)
	if len(st.Migrations) < 3 || st.Storage != "postgres" {
		t.Fatalf("应列出已执行的迁移：%+v", st.Migrations)
	}
	var res backup.Stats
	for i := 0; i < 3; i++ {
		root.must("POST", "/api/admin/ops/backup", "", 200, &res)
		time.Sleep(1100 * time.Millisecond) // 文件名精确到秒
	}
	files, _ := backup.List(dir)
	if len(files) != 2 {
		t.Fatalf("只保留最新 2 个备份，实际 %d", len(files))
	}
	if fi, err := os.Stat(res.File); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("备份文件应为 0600：%v %v", fi.Mode(), err)
	}
	if res.Counts["app_records"] == 0 || res.Counts["kb_documents_512"] == 0 || res.Counts["kb_chunks_512"] == 0 {
		t.Fatalf("备份内容：%+v", res.Counts)
	}
	var pr app.PruneResult
	root.must("POST", "/api/admin/ops/prune", "", 200, &pr)
	ts.Close()
	a.Close()

	// 恢复到另一个空库
	dst := freshDB(t)
	f, err := os.Open(filepath.Join(dir, files[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st2, err := store.OpenPG(context.Background(), dst) // 建好 app_records
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	db := st2.DB()
	ensure := func(ctx context.Context, table string) error {
		if d := backup.Dimension(table); d > 0 {
			return rag.EnsureTables(ctx, db, d)
		}
		return nil
	}
	got, err := backup.Restore(context.Background(), db, f, ensure)
	if err != nil {
		t.Fatal(err)
	}
	if got.Counts["kb_chunks_512"] != res.Counts["kb_chunks_512"] {
		t.Fatalf("恢复的行数和备份不一致：%+v vs %+v", got.Counts, res.Counts)
	}

	ts2, _ := newAccountServerDB(t, dst, t.TempDir())
	b2 := newBrowser(t, ts2)
	b2.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	b2.ws = ws.ID
	var hits struct {
		Hits []struct {
			Text string `json:"text"`
		} `json:"hits"`
	}
	b2.must("POST", "/api/kb/search", `{"query":"住宿每晚不超过多少"}`, 200, &hits)
	found := false
	for _, h := range hits.Hits {
		found = found || strings.Contains(h.Text, "600")
	}
	if !found {
		t.Fatalf("恢复后应能检索到财务部的文档：%+v", hits)
	}
	var tr []map[string]any
	b2.must("GET", "/api/traces", "", 200, &tr)
	if len(tr) == 0 {
		t.Fatal("恢复后应有运行记录")
	}
}
