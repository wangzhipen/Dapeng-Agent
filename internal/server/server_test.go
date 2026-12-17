package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
)

func newTestServer(t *testing.T, authToken, hookToken string) *httptest.Server {
	t.Helper()
	var handler http.Handler = http.NotFoundHandler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	a, err := app.New(context.Background(), app.Config{
		ConfigDir: "../..", DataDir: t.TempDir(), Timezone: "Asia/Shanghai", LLMMode: "mock",
		EmbedDim: 512, MockBiz: true, PublicURL: ts.URL, AuthToken: authToken, HookToken: hookToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if err := a.SeedKnowledge(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler = (&Server{App: a}).Handler()
	return ts
}

func do(t *testing.T, method, url, token, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAuthAndChatStream(t *testing.T) {
	ts := newTestServer(t, "secret-token", "")
	if code, _ := do(t, "GET", ts.URL+"/api/info", "", ""); code != 401 {
		t.Fatalf("没有令牌应返回 401，得到 %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/healthz", "", ""); code != 200 {
		t.Fatalf("健康检查不需要令牌，得到 %d", code)
	}
	code, body := do(t, "POST", ts.URL+"/api/chat", "secret-token", `{"agent":"helpdesk","question":"出差伙食补贴每天多少？"}`)
	if code != 200 {
		t.Fatalf("chat 状态码 %d：%s", code, body)
	}
	for _, want := range []string{"tool_call", "citations", "done", "100"} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE 输出缺少 %q：%s", want, body)
		}
	}
	code, body = do(t, "POST", ts.URL+"/api/kb/search", "secret-token", `{"query":"发布窗口","topK":2}`)
	if code != 200 || !strings.Contains(body, "ops/release-process.md") {
		t.Fatalf("检索接口：%d %s", code, body)
	}
}

func TestWebhookStartsWorkflow(t *testing.T) {
	ts := newTestServer(t, "", "hook-secret")
	if code, _ := do(t, "POST", ts.URL+"/api/hooks/ticket-triage", "", `{"ticket_id":"T-1002"}`); code != 401 {
		t.Fatalf("没有 Webhook 令牌应返回 401，得到 %d", code)
	}
	code, body := do(t, "POST", ts.URL+"/api/hooks/ticket-triage", "", `{"ticket_id":"T-1002"}`, "X-Hook-Token", "hook-secret")
	if code != 202 || !strings.Contains(body, "succeeded") {
		t.Fatalf("Webhook：%d %s", code, body)
	}
}
