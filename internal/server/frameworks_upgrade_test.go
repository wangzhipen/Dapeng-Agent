package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFrameworksConfirmDedupeSSEAndInternalConfig(t *testing.T) {
	ts, a := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.ws = "default"

	// 创建只读成员
	root.must("POST", "/api/admin/users", `{"email":"ro@corp.test","password":"init1234","workspace":"default","role":"viewer"}`, 201, nil)
	ro := newBrowser(t, ts)
	ro.must("POST", "/api/auth/login", `{"email":"ro@corp.test","password":"init1234"}`, 200, nil)
	ro.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"ro567890"}`, 200, nil)
	ro.ws = "default"

	// 1. 写操作查重接口（只读安全）
	var dedupeOut map[string]any
	ro.must("POST", "/api/tools/biz_ticket_create/dedupe", `{"args":{"title":"VPN 连不上","description":"认证失败"}}`, 200, &dedupeOut)
	if dedupeOut["similar"] == nil {
		t.Fatalf("应返回 similar 字段：%v", dedupeOut)
	}

	// 2. 写操作确认执行接口：viewer 被拒；缺确认头被拒；member+ 带确认头可执行
	ro.must("POST", "/api/tools/biz_ticket_create/confirm-execute", `{"args":{"title":"测试","description":"说明"}}`, 403, nil)
	root.must("POST", "/api/tools/biz_ticket_create/confirm-execute", `{"args":{"title":"测试","description":"说明"}}`, 403, nil)

	// 带 X-Dapeng-Confirm: approved 执行
	req, _ := http.NewRequest("POST", ts.URL+"/api/tools/biz_ticket_create/confirm-execute", strings.NewReader(`{"args":{"title":"测试单","description":"打印机卡纸"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(ClientHeader, "web")
	req.Header.Set("X-Workspace", "default")
	req.Header.Set("X-Dapeng-Confirm", "approved")
	resp, err := root.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("带确认头的管理员应可执行写操作：%v %v", resp, err)
	}
	resp.Body.Close()

	// 3. 内部模型配置接口：未配 PY_SERVICE_TOKEN 返回 404；配了后校验令牌
	r0, _ := http.Get(ts.URL + "/api/internal/llm-config")
	if r0.StatusCode != 404 {
		t.Fatalf("未设 PY_SERVICE_TOKEN 应返回 404，实际 %d", r0.StatusCode)
	}
	r0.Body.Close()

	a.Cfg.PyServiceToken = "svc-secret"
	r1, _ := http.Get(ts.URL + "/api/internal/llm-config")
	if r1.StatusCode != 401 {
		t.Fatalf("缺服务令牌应返回 401，实际 %d", r1.StatusCode)
	}
	r1.Body.Close()
	reqCfg, _ := http.NewRequest("GET", ts.URL+"/api/internal/llm-config", nil)
	reqCfg.Header.Set("X-Service-Token", "svc-secret")
	r2, err := http.DefaultClient.Do(reqCfg)
	if err != nil || r2.StatusCode != 200 {
		t.Fatalf("正确服务令牌应返回 200：%v %v", r2, err)
	}
	r2.Body.Close()

	// 4. SSE 流式代理与 agent_confirm 权限门禁
	py := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprintf(w, "data: {\"type\":\"delta\",\"runId\":\"lc_1\",\"data\":\"%s\"}\n\n", r.URL.Path)
		fmt.Fprint(w, "data: {\"type\":\"done\",\"runId\":\"lc_1\",\"data\":{\"answer\":\"ok\"}}\n\n")
	}))
	defer py.Close()
	a.Cfg.PyAgentURL = py.URL

	ro.must("POST", "/api/frameworks/agent_confirm", `{"runId":"lc_1","approve":true}`, 403, nil)
	sseReq, _ := http.NewRequest("POST", ts.URL+"/api/frameworks/agent_stream", strings.NewReader(`{"question":"你好"}`))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set(ClientHeader, "web")
	sseReq.Header.Set("X-Workspace", "default")
	sseResp, err := root.c.Do(sseReq)
	if err != nil || sseResp.StatusCode != 200 || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE 代理失败：%v %v", sseResp, err)
	}
	sseResp.Body.Close()
}
