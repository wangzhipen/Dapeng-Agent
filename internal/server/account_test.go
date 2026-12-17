package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
)

// browser 模拟一个登录了的浏览器：带 Cookie 和前端的请求头。
type browser struct {
	t  *testing.T
	c  *http.Client
	ts *httptest.Server
	ws string
}

func newBrowser(t *testing.T, ts *httptest.Server) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, c: &http.Client{Jar: jar}, ts: ts}
}

func (b *browser) req(method, path, body string, out any) int {
	b.t.Helper()
	r, _ := http.NewRequest(method, b.ts.URL+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(ClientHeader, "web")
	if b.ws != "" {
		r.Header.Set("X-Workspace", b.ws)
	}
	resp, err := b.c.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			b.t.Fatalf("%s %s：解析响应失败 %v：%s", method, path, err, data)
		}
	}
	if resp.StatusCode >= 300 {
		b.t.Logf("%s %s -> %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return resp.StatusCode
}

func (b *browser) must(method, path, body string, want int, out any) {
	b.t.Helper()
	if code := b.req(method, path, body, out); code != want {
		b.t.Fatalf("%s %s：期望 %d，得到 %d", method, path, want, code)
	}
}

func newAccountServer(t *testing.T) (*httptest.Server, *app.App) {
	return newAccountServerDB(t, "", t.TempDir())
}

func newAccountServerDB(t *testing.T, dsn, dataDir string) (*httptest.Server, *app.App) {
	t.Helper()
	return newAccountServerWith(t, dsn, dataDir, nil)
}

// newAccountServerWith 和 newAccountServerDB 一样，但可以在启动前改配置（限流、备份目录等）。
func newAccountServerWith(t *testing.T, dsn, dataDir string, edit func(*app.Config)) (*httptest.Server, *app.App) {
	t.Helper()
	var handler http.Handler = http.NotFoundHandler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	cfg := app.Config{
		ConfigDir: "../..", DataDir: dataDir, Timezone: "Asia/Shanghai", LLMMode: "mock", DatabaseURL: dsn,
		EmbedDim: 512, MockBiz: true, PublicURL: ts.URL, AdminEmail: "root@corp.test", AdminPassword: "rootpass1",
	}
	if edit != nil {
		edit(&cfg)
	}
	a, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if err := a.SeedKnowledge(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler = (&Server{App: a}).Handler()
	return ts, a
}

func TestLoginFlow(t *testing.T) {
	ts, _ := newAccountServer(t)
	b := newBrowser(t, ts)
	b.must("GET", "/api/me", "", 401, nil)
	b.must("GET", "/api/info", "", 401, nil)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"wrong-pass1"}`, 401, nil)
	var me struct {
		User struct {
			Email      string `json:"email"`
			SuperAdmin bool   `json:"superAdmin"`
		} `json:"user"`
		Workspaces []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"workspaces"`
	}
	b.must("POST", "/api/auth/login", `{"email":"ROOT@corp.test","password":"rootpass1"}`, 200, &me)
	if !me.User.SuperAdmin || len(me.Workspaces) != 1 || me.Workspaces[0].ID != "default" || me.Workspaces[0].Role != "admin" {
		t.Fatalf("登录返回：%+v", me)
	}
	b.must("GET", "/api/info", "", 200, nil)

	// 用 Cookie 时，修改类请求不带前端头会被拒（防跨站请求伪造）
	r, _ := http.NewRequest("POST", ts.URL+"/api/kb/search", strings.NewReader(`{"query":"报销"}`))
	resp, err := b.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("缺少 %s 头应返回 403，得到 %d", ClientHeader, resp.StatusCode)
	}

	b.must("POST", "/api/auth/logout", "", 200, nil)
	b.must("GET", "/api/info", "", 401, nil)
}

func TestRolesAndWorkspaceIsolation(t *testing.T) {
	ts, a := newAccountServer(t)
	rolesAndIsolation(t, ts, a)
}

// 同一套流程在 PostgreSQL 上再跑一遍
func TestRolesAndWorkspaceIsolationPG(t *testing.T) {
	ts, a := newAccountServerDB(t, freshDB(t), t.TempDir())
	rolesAndIsolation(t, ts, a)
}

func rolesAndIsolation(t *testing.T, ts *httptest.Server, a *app.App) {
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)

	// 平台管理员建两个用户和一个空间
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"财务部"}`, 201, &ws)
	var alice, bob struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/users", `{"email":"alice@corp.test","password":"init1234","workspace":"`+ws.ID+`","role":"admin"}`, 201, &alice)
	root.must("POST", "/api/admin/users", `{"email":"bob@corp.test","password":"init1234"}`, 201, &bob)
	root.must("POST", "/api/admin/users", `{"email":"bob@corp.test","password":"init1234"}`, 409, nil)

	// 管理员代设的密码登录后必须先改
	al := newBrowser(t, ts)
	al.must("POST", "/api/auth/login", `{"email":"alice@corp.test","password":"init1234"}`, 200, nil)
	al.ws = ws.ID
	al.must("GET", "/api/info", "", 403, nil)
	al.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"alice5678"}`, 200, nil)
	al.must("GET", "/api/info", "", 200, nil)

	// alice 是财务部管理员，但不是平台管理员，也不在默认空间
	al.must("GET", "/api/admin/users", "", 403, nil)
	al.ws = "default"
	al.must("GET", "/api/info", "", 403, nil)
	al.ws = ws.ID

	// alice 在财务部加文档；默认空间看不到
	al.must("POST", "/api/kb/docs", `{"title":"财务部私有制度","source":"fin/secret.md","text":"财务部内部审批口令流程：所有付款需要两人复核，代号青鸟。"}`, 201, nil)
	var hits struct {
		Hits []struct {
			Source string `json:"source"`
		} `json:"hits"`
	}
	al.must("POST", "/api/kb/search", `{"query":"青鸟 两人复核","topK":3}`, 200, &hits)
	if len(hits.Hits) == 0 || hits.Hits[0].Source != "fin/secret.md" {
		t.Fatalf("财务部应能检索到自己的文档：%+v", hits)
	}
	root.ws = "default"
	root.must("POST", "/api/kb/search", `{"query":"青鸟 两人复核","topK":5}`, 200, &hits)
	for _, h := range hits.Hits {
		if h.Source == "fin/secret.md" {
			t.Fatal("默认空间不应检索到财务部的文档")
		}
	}
	var docs struct {
		Documents []struct {
			ID string `json:"id"`
		} `json:"documents"`
	}
	al.must("GET", "/api/kb/docs", "", 200, &docs)
	if len(docs.Documents) != 1 {
		t.Fatalf("财务部应只有 1 篇文档，得到 %d", len(docs.Documents))
	}
	// 别的空间的文档 ID 不能跨空间删除
	root.must("DELETE", "/api/kb/docs/"+docs.Documents[0].ID, "", 404, nil)

	// 邀请 bob 为只读成员：能看、能问，不能改
	bb := newBrowser(t, ts)
	bb.must("POST", "/api/auth/login", `{"email":"bob@corp.test","password":"init1234"}`, 200, nil)
	bb.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"bob56789"}`, 200, nil)
	bb.ws = ws.ID
	bb.must("GET", "/api/kb/docs", "", 403, nil)
	al.must("POST", "/api/members", `{"email":"nobody@corp.test","role":"viewer"}`, 404, nil)
	al.must("POST", "/api/members", `{"email":"bob@corp.test","role":"viewer"}`, 201, nil)
	al.must("POST", "/api/members", `{"email":"bob@corp.test","role":"viewer"}`, 409, nil)
	bb.must("GET", "/api/kb/docs", "", 200, nil)
	bb.must("POST", "/api/kb/search", `{"query":"青鸟"}`, 200, nil)
	bb.must("POST", "/api/kb/docs", `{"title":"x","source":"x.md","text":"内容内容内容"}`, 403, nil)
	bb.must("DELETE", "/api/kb/docs/"+docs.Documents[0].ID, "", 403, nil)
	bb.must("POST", "/api/workflows/ticket-triage/run", `{"inputs":{"ticket_id":"T-1001"}}`, 403, nil)
	bb.must("POST", "/api/members", `{"email":"root@corp.test","role":"viewer"}`, 403, nil)
	bb.must("GET", "/api/audit", "", 403, nil)

	// 升为成员后可以改知识库，但不能发布提示词（需要管理员）
	al.must("PATCH", "/api/members/"+bob.ID, `{"role":"member"}`, 200, nil)
	bb.must("POST", "/api/kb/docs", `{"title":"bob 的笔记","source":"fin/bob.md","text":"月底结账前核对银行流水。"}`, 201, nil)
	bb.must("POST", "/api/prompts/assistant/active", `{"version":"v1"}`, 403, nil)
	al.must("POST", "/api/prompts/assistant/active", `{"version":"v1"}`, 200, nil)

	// 建空间的平台管理员也是该空间管理员；把他移出后，alice 成了最后一个管理员，不能被降级
	var rootMe struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	root.must("GET", "/api/me", "", 200, &rootMe)
	al.must("DELETE", "/api/members/"+rootMe.User.ID, "", 200, nil)
	al.must("PATCH", "/api/members/"+alice.ID, `{"role":"member"}`, 400, nil)
	al.must("DELETE", "/api/members/"+alice.ID, "", 400, nil)

	// 审计日志记录了这些操作
	var entries []struct {
		Action string `json:"action"`
		Actor  string `json:"actor"`
		Result string `json:"result"`
	}
	al.must("GET", "/api/audit", "", 200, &entries)
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action+"|"+e.Actor] = true
	}
	for _, want := range []string{"kb.add|alice@corp.test", "member.add|alice@corp.test", "member.update|alice@corp.test", "kb.add|bob@corp.test", "prompt.publish|alice@corp.test"} {
		if !seen[want] {
			t.Errorf("审计日志缺少 %s：%+v", want, entries)
		}
	}
	var global []struct {
		Action string `json:"action"`
		Result string `json:"result"`
	}
	root.must("GET", "/api/admin/audit", "", 200, &global)
	var loginOK, created bool
	for _, e := range global {
		loginOK = loginOK || (e.Action == "auth.login" && e.Result == "ok")
		created = created || e.Action == "user.create"
	}
	if !loginOK || !created {
		t.Fatalf("全局审计应有登录和建用户记录：%+v", global)
	}

	// 停用 bob 后立即失效
	root.must("PATCH", "/api/admin/users/"+bob.ID, `{"disabled":true}`, 200, nil)
	bb.must("GET", "/api/kb/docs", "", 401, nil)

	// 删除空间：数据一并删除，成员失去访问
	root.must("DELETE", "/api/admin/workspaces/default", "", 400, nil)
	root.must("DELETE", "/api/admin/workspaces/"+ws.ID, "", 200, nil)
	al.must("GET", "/api/kb/docs", "", 403, nil)
	if _, ok := a.Auth.Workspace(ws.ID); ok {
		t.Fatal("空间应已删除")
	}
}

func TestAPIKeyAccess(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var created struct {
		Token string `json:"token"`
		Key   struct {
			ID string `json:"id"`
		} `json:"key"`
	}
	root.must("POST", "/api/me/keys", `{"name":"运维脚本"}`, 201, &created)
	if !strings.HasPrefix(created.Token, "dpk_") {
		t.Fatalf("Key：%+v", created)
	}
	// API Key 不需要前端头，也不能再创建新 Key
	if code, _ := do(t, "POST", ts.URL+"/api/kb/search", created.Token, `{"query":"报销"}`); code != 200 {
		t.Fatalf("API Key 调用：%d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/api/me/keys", created.Token, `{"name":"再来一个"}`); code != 403 {
		t.Fatalf("API Key 不应能创建新 Key：%d", code)
	}
	root.must("DELETE", "/api/me/keys/"+created.Key.ID, "", 200, nil)
	if code, _ := do(t, "GET", ts.URL+"/api/info", created.Token, ""); code != 401 {
		t.Fatalf("删除后 Key 应失效：%d", code)
	}
}
