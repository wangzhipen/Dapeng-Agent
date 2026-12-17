package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestToolCallOnlyRunsReadTools(t *testing.T) {
	ts := newTestServer(t, "secret-token", "")
	code, body := do(t, "POST", ts.URL+"/api/tools/calculator/call", "secret-token", `{"args":{"expression":"500*3"}}`)
	if code != 200 || !strings.Contains(body, `"result":1500`) {
		t.Fatalf("只读工具应能调用：%d %s", code, body)
	}
	code, body = do(t, "POST", ts.URL+"/api/tools/knowledge_search/call", "secret-token", `{"args":{"query":"VPN 认证失败"}}`)
	if code != 200 || !strings.Contains(body, "vpn-guide.md") {
		t.Fatalf("知识库检索工具应能调用：%d %s", code, body)
	}
	code, body = do(t, "POST", ts.URL+"/api/tools/biz_ticket_create/call", "secret-token", `{"args":{"title":"x"}}`)
	if code != 403 || !strings.Contains(body, "人工确认") {
		t.Fatalf("写工具必须拒绝：%d %s", code, body)
	}
	if code, _ = do(t, "POST", ts.URL+"/api/tools/nope/call", "secret-token", `{}`); code != 404 {
		t.Fatalf("不存在的工具应返回 404，得到 %d", code)
	}
	if code, _ = do(t, "POST", ts.URL+"/api/tools/calculator/call", "", `{}`); code != 401 {
		t.Fatalf("没有令牌应返回 401，得到 %d", code)
	}
	code, body = do(t, "POST", ts.URL+"/api/tools/calculator/call", "secret-token", `{"args":{"expression":"1/"}}`)
	if code != 400 {
		t.Fatalf("工具出错应返回 400：%d %s", code, body)
	}
}

// fakePy 记录 agent-py 收到的请求。
type fakePy struct {
	mu   sync.Mutex
	reqs []*http.Request
	body []string
}

func (f *fakePy) handler(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs, f.body = append(f.reqs, r), append(f.body, string(b))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/healthz":
		w.Write([]byte(`{"status":"ok","frameworks":{"langchain":"1.7.0"}}`))
	case "/v1/rag/eval":
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"评测集不存在"}`))
	default:
		json.NewEncoder(w).Encode(map[string]string{"path": r.URL.Path, "query": r.URL.RawQuery})
	}
}

func (f *fakePy) last() (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1], f.body[len(f.body)-1]
}

func TestFrameworksProxy(t *testing.T) {
	ts, a := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.ws = "default"

	// 没配置时说明未启用
	var st map[string]any
	root.must("GET", "/api/frameworks/status", "", 200, &st)
	if st["configured"] != false {
		t.Fatalf("未配置时 configured 应为 false：%v", st)
	}
	root.must("POST", "/api/frameworks/agent", `{}`, 503, nil)

	// agent-py 不在线
	a.Cfg.PyAgentURL = "http://127.0.0.1:1"
	root.must("GET", "/api/frameworks/status", "", 200, &st)
	if st["online"] != false || st["error"] == nil {
		t.Fatalf("连不上时 online 应为 false：%v", st)
	}

	py := &fakePy{}
	srv := httptest.NewServer(http.HandlerFunc(py.handler))
	t.Cleanup(srv.Close)
	a.Cfg.PyAgentURL, a.Cfg.PyServiceToken = srv.URL, "svc-token"

	root.must("GET", "/api/frameworks/status", "", 200, &st)
	if st["online"] != true {
		t.Fatalf("应在线：%v", st)
	}
	var out map[string]string
	root.must("POST", "/api/frameworks/agent", `{"question":"你好"}`, 200, &out)
	if out["path"] != "/v1/agent/chat" {
		t.Fatalf("应转发到 /v1/agent/chat：%v", out)
	}
	r, body := py.last()
	if body != `{"question":"你好"}` || r.Header.Get("X-Workspace") != "default" || r.Header.Get("X-Service-Token") != "svc-token" {
		t.Fatalf("转发内容不对：%s %v", body, r.Header)
	}
	if !strings.Contains(r.Header.Get("Cookie"), "=") || r.Header.Get(ClientHeader) != "web" {
		t.Fatalf("应带上调用者的登录凭据：%v", r.Header)
	}

	// GET 带查询参数，去掉 workspace
	root.must("GET", "/api/frameworks/documents?splitter=markdown&workspace=default", "", 200, &out)
	if out["path"] != "/v1/rag/local/documents" || out["query"] != "splitter=markdown" {
		t.Fatalf("GET 转发不对：%v", out)
	}
	// agent-py 的错误原样返回
	root.must("POST", "/api/frameworks/eval", `{"set":"x"}`, 400, nil)
	root.must("POST", "/api/frameworks/unknown", `{}`, 404, nil)

	// 只读成员可以问答，不能重建本地索引
	root.must("POST", "/api/admin/users", `{"email":"vic@corp.test","password":"init1234","workspace":"default","role":"viewer"}`, 201, nil)
	vic := newBrowser(t, ts)
	vic.must("POST", "/api/auth/login", `{"email":"vic@corp.test","password":"init1234"}`, 200, nil)
	vic.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"vic567890"}`, 200, nil)
	vic.ws = "default"
	vic.must("POST", "/api/frameworks/query", `{"question":"x"}`, 200, nil)
	vic.must("POST", "/api/frameworks/reindex", `{}`, 403, nil)
	root.must("POST", "/api/frameworks/reindex", `{"engine":"local"}`, 200, &out)
	if out["path"] != "/v1/rag/local/reindex" {
		t.Fatalf("管理员应能重建：%v", out)
	}
}
