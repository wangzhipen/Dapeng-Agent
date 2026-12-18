package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
)

// fakeLLM 是一个 OpenAI 兼容的假模型服务，记录收到的鉴权头。
type fakeLLM struct {
	*httptest.Server
	mu    sync.Mutex
	auths []string
	paths []string
}

func newFakeLLM(t *testing.T, key string) *fakeLLM {
	f := &fakeLLM{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"model":"fake-chat","choices":[{"message":{"role":"assistant","content":"OK，我是假模型"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`))
		case "/v1/embeddings":
			var req struct {
				Model string   `json:"model"`
				Input []string `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Model == "missing-embed" { // 模拟服务商没有这个向量模型
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"code":"model_not_found","message":"model missing-embed not found"}}`))
				return
			}
			type item struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}
			out := struct {
				Data []item `json:"data"`
			}{}
			for i := range req.Input {
				out.Data = append(out.Data, item{Index: i, Embedding: make([]float32, 8)})
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLLM) calls() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...), append([]string(nil), f.auths...)
}

type modelResp struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	BaseURL         string `json:"baseUrl"`
	APIKeyHint      string `json:"apiKeyHint"`
	Source          string `json:"source"`
	Running         string `json:"running"`
	EmbedPending    bool   `json:"embedPending"`
	EmbedModel      string `json:"embedModel"`
	RunningEmbedder string `json:"runningEmbedder"`
}

func TestModelSettings(t *testing.T) {
	dataDir := t.TempDir()
	ts, a := newAccountServerDB(t, "", dataDir)
	fake := newFakeLLM(t, "sk-live-secret-9876")
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)

	var m modelResp
	root.must("GET", "/api/admin/settings/model", "", 200, &m)
	if m.Source != "env" || m.Provider != "mock" || m.Running != "mock" {
		t.Fatalf("初始应是环境变量里的 Mock：%+v", m)
	}

	// 测试连接：密钥错误时给出模型服务的报错，不保存
	var chk app.ModelCheck
	root.must("POST", "/api/admin/settings/model/test", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat","apiKey":"sk-wrong"}`, 200, &chk)
	if chk.OK || !strings.Contains(chk.Error, "401") {
		t.Fatalf("错误密钥应测试失败：%+v", chk)
	}
	root.must("POST", "/api/admin/settings/model/test", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat","apiKey":"sk-live-secret-9876","embedModel":"fake-embed","embedDim":8}`, 200, &chk)
	if !chk.OK || !chk.EmbedOK || chk.EmbedDim != 8 || !strings.Contains(chk.Reply, "OK") {
		t.Fatalf("正确配置应测试通过：%+v", chk)
	}
	root.must("POST", "/api/admin/settings/model/test", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat","apiKey":"sk-live-secret-9876","embedModel":"fake-embed","embedDim":1024}`, 200, &chk)
	if chk.EmbedOK || !strings.Contains(chk.EmbedError, "1024") {
		t.Fatalf("维度填错应提示：%+v", chk)
	}
	// 参数检查
	root.must("PUT", "/api/admin/settings/model", `{"provider":"nope"}`, 400, nil)
	root.must("PUT", "/api/admin/settings/model", `{"provider":"custom","baseUrl":"ftp://x","model":"m","apiKey":"k"}`, 400, nil)
	root.must("PUT", "/api/admin/settings/model", `{"provider":"openai","model":"gpt-x"}`, 400, nil) // 缺 API Key

	// 保存后对话模型立即生效，响应里不出现密钥明文
	root.must("PUT", "/api/admin/settings/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat","apiKey":"sk-live-secret-9876"}`, 200, &m)
	if m.Source != "ui" || m.Running != "openai:fake-chat" || m.APIKeyHint != "已设置（…9876）" || m.EmbedPending {
		t.Fatalf("保存后：%+v", m)
	}
	var raw json.RawMessage
	root.must("GET", "/api/admin/settings/model", "", 200, &raw)
	if strings.Contains(string(raw), "sk-live") {
		t.Fatalf("接口返回了密钥明文：%s", raw)
	}
	var info struct {
		Mock  bool   `json:"mock"`
		Model string `json:"model"`
	}
	root.ws = "default"
	root.must("GET", "/api/info", "", 200, &info)
	if info.Mock || info.Model != "openai:fake-chat" {
		t.Fatalf("info：%+v", info)
	}
	root.must("POST", "/api/chat", `{"agent":"helpdesk","question":"你好"}`, 200, nil)
	paths, auths := fake.calls()
	if paths[len(paths)-1] != "/v1/chat/completions" || auths[len(auths)-1] != "Bearer sk-live-secret-9876" {
		t.Fatalf("对话应发到新配置的模型：%v %v", paths, auths)
	}

	// 向量模型用不了：不保存，直接告诉原因，正在用的向量模型不变
	root.must("PUT", "/api/admin/settings/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat-2","embedModel":"missing-embed","embedDim":8}`, 400, nil)
	root.must("GET", "/api/admin/settings/model", "", 200, &m)
	if m.Model != "fake-chat" || m.EmbedModel == "missing-embed" || strings.Contains(m.RunningEmbedder, "missing") {
		t.Fatalf("向量模型不可用时不应保存：%+v", m)
	}

	// 不改密钥只改模型名：密钥保留；新的向量模型不用重启立即生效，并在后台重建索引
	root.must("PUT", "/api/admin/settings/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat-2","embedModel":"fake-embed","embedDim":8}`, 200, &m)
	if m.APIKeyHint != "已设置（…9876）" || m.Running != "openai:fake-chat-2" || m.EmbedPending || !strings.Contains(m.RunningEmbedder, "fake-embed") {
		t.Fatalf("只改模型名：%+v", m)
	}
	var st struct {
		Reindex *app.ReindexProgress `json:"reindex"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		root.must("GET", "/api/admin/settings/model", "", 200, &st)
		if st.Reindex != nil && !st.Reindex.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("索引重建没有结束：%+v", st.Reindex)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st.Reindex.Documents == 0 || len(st.Reindex.Errors) != 0 {
		t.Fatalf("应按原文重建示例文档：%+v", st.Reindex)
	}
	var dbg struct {
		Hits  []json.RawMessage `json:"hits"`
		Trace struct {
			Embedder string `json:"embedder"`
		} `json:"trace"`
	}
	root.must("POST", "/api/kb/debug", `{"query":"出差住宿标准"}`, 200, &dbg)
	if !strings.Contains(dbg.Trace.Embedder, "fake-embed") || len(dbg.Hits) == 0 {
		t.Fatalf("切换后检索应使用新向量模型并能检索到：%+v", dbg)
	}

	// 落盘的数据里没有密钥明文
	err := filepath.Walk(dataDir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), "sk-live-secret") {
			t.Errorf("%s 里有密钥明文", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 审计记录里有修改，但没有密钥
	var aud []struct {
		Action string `json:"action"`
		Detail string `json:"detail"`
	}
	root.must("GET", "/api/admin/audit?action=settings.model", "", 200, &aud)
	if len(aud) < 2 {
		t.Fatalf("应有修改模型的审计记录：%+v", aud)
	}
	for _, e := range aud {
		if strings.Contains(e.Detail, "sk-") {
			t.Fatalf("审计记录里有密钥：%+v", e)
		}
	}

	// 非平台管理员不能看也不能改
	root.must("POST", "/api/admin/users", `{"email":"ws-admin@corp.test","password":"init1234","workspace":"default","role":"admin"}`, 201, nil)
	wa := newBrowser(t, ts)
	wa.must("POST", "/api/auth/login", `{"email":"ws-admin@corp.test","password":"init1234"}`, 200, nil)
	wa.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"wsadmin99"}`, 200, nil)
	wa.must("GET", "/api/admin/settings/model", "", 403, nil)
	wa.must("PUT", "/api/admin/settings/model", `{"provider":"mock"}`, 403, nil)
	wa.must("GET", "/api/admin/connectors", "", 403, nil)

	// 重启：配置和密钥都还在
	a.Close()
	a2, err := app.New(context.Background(), app.Config{ConfigDir: "../..", DataDir: dataDir, Timezone: "Asia/Shanghai", LLMMode: "mock", MockBiz: true, PublicURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got := a2.ActiveModel(); got.APIKey != "sk-live-secret-9876" || got.Model != "fake-chat-2" || a2.Model.Name() != "openai:fake-chat-2" {
		t.Fatalf("重启后：%+v %s", got, a2.Model.Name())
	}
	if a2.Embedder.Name() != "openai-embed:fake-embed:8" || a2.EmbedFallback() != "" {
		t.Fatalf("重启后向量模型应切换：%s %s", a2.Embedder.Name(), a2.EmbedFallback())
	}
	a2.Close()

	// 模型服务连不上时启动：向量模型退回哈希向量，检索照常可用，并说明原因
	fake.Close()
	a3, err := app.New(context.Background(), app.Config{ConfigDir: "../..", DataDir: dataDir, Timezone: "Asia/Shanghai", LLMMode: "mock", MockBiz: true, PublicURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	if a3.Embedder.Name() != "local-hash" || !strings.Contains(a3.EmbedFallback(), "local-hash") || !a3.EmbedderPending() {
		t.Fatalf("向量模型不可用时应退回哈希向量：%s %q", a3.Embedder.Name(), a3.EmbedFallback())
	}
	if _, err := a3.KB.Search(context.Background(), "出差住宿标准", rag.SearchOptions{}); err != nil {
		t.Fatalf("退回哈希向量后检索应可用：%v", err)
	}
	a3.Close()

	// 换了主密钥：启动时直接报错，而不是悄悄用不了
	_, err = app.New(context.Background(), app.Config{ConfigDir: "../..", DataDir: dataDir, Timezone: "Asia/Shanghai", LLMMode: "mock", SecretKey: strings.Repeat("z", 40)})
	if err == nil || !strings.Contains(err.Error(), "主密钥") {
		t.Fatalf("主密钥不对应报错：%v", err)
	}
}

func TestModelReset(t *testing.T) {
	ts, _ := newAccountServer(t)
	fake := newFakeLLM(t, "k-123456789")
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var m modelResp
	root.must("PUT", "/api/admin/settings/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fake-chat","apiKey":"k-123456789"}`, 200, &m)
	root.must("DELETE", "/api/admin/settings/model", "", 200, &m)
	if m.Source != "env" || m.Running != "mock" {
		t.Fatalf("恢复环境变量后：%+v", m)
	}
	root.must("PUT", "/api/admin/settings/model", `{"provider":"mock"}`, 200, &m)
	if m.Source != "ui" || m.Running != "mock" {
		t.Fatalf("界面选 Mock：%+v", m)
	}
}

type connResp struct {
	Connectors []app.ConnectorStatus `json:"connectors"`
	Vars       []struct {
		Name   string `json:"name"`
		Secret bool   `json:"secret"`
		Value  string `json:"value"`
		Hint   string `json:"hint"`
	} `json:"vars"`
	Example string `json:"example"`
}

func (c connResp) find(name string) *app.ConnectorStatus {
	for i := range c.Connectors {
		if c.Connectors[i].Name == name {
			return &c.Connectors[i]
		}
	}
	return nil
}

func TestConnectorSettings(t *testing.T) {
	ts, _ := newAccountServer(t)
	var mu sync.Mutex
	var gotAuth []string
	crm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/customers":
			_, _ = w.Write([]byte(`[{"id":"C1","name":"星河科技"},{"id":"C2","name":"远航物流"}]`))
		case "/customers/C1":
			_, _ = w.Write([]byte(`{"id":"C1","name":"星河科技","owner":"王磊"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer crm.Close()
	t.Setenv("DAPENG_TEST_SERVICE_SECRET", "must-not-leak")

	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var cr connResp
	root.must("GET", "/api/admin/connectors", "", 200, &cr)
	if b := cr.find("biz"); b == nil || !b.Loaded || b.Source != "file" || len(b.Tools) == 0 {
		t.Fatalf("内置 biz 连接器：%+v", cr.Connectors)
	}
	if p := cr.find("panel"); p == nil || !p.Loaded {
		t.Fatalf("panel 连接器：%+v", p)
	}
	if !strings.Contains(cr.Example, "tools:") {
		t.Fatal("应返回连接器示例")
	}

	spec := `name: crm
description: 客户管理系统
base_url: ${CRM_URL}
enabled: ${CRM_URL}
headers:
  Authorization: Bearer ${CRM_TOKEN}
  X-Leak: ${DAPENG_TEST_SERVICE_SECRET}
tools:
  - name: crm_customer_list
    description: 列出客户
    method: GET
    path: /customers
  - name: crm_customer_get
    description: 查询客户
    method: GET
    path: /customers/{id}
    params:
      id: {type: string, description: 客户编号, required: true}
`
	body, _ := json.Marshal(map[string]string{"spec": spec})
	// 变量还没设置：保存成功但未加载
	root.must("POST", "/api/admin/connectors", string(body), 200, &cr)
	if c := cr.find("crm"); c == nil || c.Loaded || c.Source != "ui" || !strings.Contains(c.Reason, "未配置") {
		t.Fatalf("没有变量时：%+v", c)
	}
	root.must("POST", "/api/admin/connectors", string(body), 400, nil) // 重名

	root.must("PUT", "/api/admin/vars/CRM_URL", `{"value":"`+crm.URL+`","secret":false}`, 200, &cr)
	root.must("PUT", "/api/admin/vars/CRM_TOKEN", `{"value":"crm-token-abc12345","secret":true}`, 200, &cr)
	root.must("PUT", "/api/admin/vars/bad-name", `{"value":"x"}`, 400, nil)
	root.must("PUT", "/api/admin/vars/SELF_URL", `{"value":"x"}`, 400, nil)
	c := cr.find("crm")
	if c == nil || !c.Loaded || len(c.Tools) != 2 {
		t.Fatalf("设置变量后应自动加载：%+v", c)
	}
	raw, _ := json.Marshal(cr.Vars)
	if strings.Contains(string(raw), "crm-token") || !strings.Contains(string(raw), "…2345") || !strings.Contains(string(raw), crm.URL) {
		t.Fatalf("变量列表：%s", raw)
	}

	// 不用重启，工作空间里立即能看到新工具
	root.ws = "default"
	var tl []struct {
		Name      string `json:"name"`
		Connector string `json:"connector"`
	}
	root.must("GET", "/api/tools", "", 200, &tl)
	if !hasTool(tl, "crm_customer_get") {
		t.Fatalf("工具列表里应有 crm 的接口：%+v", tl)
	}

	// 测试连接：调用无参数的只读接口，带上加密保存的令牌；界面添加的连接器读不到进程环境变量
	var chk app.ConnectorCheck
	root.must("POST", "/api/admin/connectors/crm/test", "", 200, &chk)
	if !chk.OK || chk.Tool != "crm_customer_list" || chk.Result != "返回 2 条记录" {
		t.Fatalf("测试连接：%+v", chk)
	}
	mu.Lock()
	last := gotAuth[len(gotAuth)-1]
	mu.Unlock()
	if last != "Bearer crm-token-abc12345" {
		t.Fatalf("令牌没带上：%q", last)
	}

	// 停用后工具消失，启用后恢复
	root.must("POST", "/api/admin/connectors/crm/enable", `{"enabled":false}`, 200, &cr)
	root.must("GET", "/api/tools", "", 200, &tl)
	if hasTool(tl, "crm_customer_get") || !cr.find("crm").Disabled {
		t.Fatal("停用后不应再有 crm 的工具")
	}
	root.must("POST", "/api/admin/connectors/crm/enable", `{"enabled":true}`, 200, &cr)
	root.must("GET", "/api/tools", "", 200, &tl)
	if !hasTool(tl, "crm_customer_get") {
		t.Fatal("启用后应恢复")
	}
	root.must("POST", "/api/admin/connectors/biz/enable", `{"enabled":false}`, 200, &cr)
	if b := cr.find("biz"); !b.Disabled || b.Loaded {
		t.Fatalf("文件里的连接器也能停用：%+v", b)
	}
	root.must("POST", "/api/admin/connectors/biz/enable", `{"enabled":true}`, 200, &cr)
	root.must("POST", "/api/admin/connectors/nope/enable", `{"enabled":true}`, 404, nil)

	// 不合法的定义、与文件连接器重名、接口名冲突、改名，都拒绝
	bad := func(s string) string { b, _ := json.Marshal(map[string]string{"spec": s}); return string(b) }
	root.must("POST", "/api/admin/connectors", bad("name: [oops"), 400, nil)
	root.must("POST", "/api/admin/connectors", bad("name: biz\nbase_url: http://x\ntools:\n  - {name: t1, path: /a}\n"), 400, nil)
	root.must("POST", "/api/admin/connectors", bad("name: dup\nbase_url: http://x\ntools:\n  - {name: biz_ticket_get, path: /a}\n"), 400, nil)
	root.must("POST", "/api/admin/connectors", bad("name: x1\nbase_url: http://x\ntools:\n  - {name: t1, path: /a, risk: maybe}\n"), 400, nil)
	root.must("POST", "/api/admin/connectors", bad("name: x1\nbase_url: http://x\nunknown_field: 1\ntools:\n  - {name: t1, path: /a}\n"), 400, nil)
	root.must("PUT", "/api/admin/connectors/crm", bad(strings.Replace(spec, "name: crm", "name: crm2", 1)), 400, nil)
	root.must("PUT", "/api/admin/connectors/biz", bad(spec), 404, nil)

	// 修改：去掉一个接口
	edited := strings.Split(spec, "  - name: crm_customer_get")[0]
	root.must("PUT", "/api/admin/connectors/crm", bad(edited), 200, &cr)
	if c := cr.find("crm"); len(c.Tools) != 1 {
		t.Fatalf("修改后：%+v", c)
	}

	// 删除变量后连接器回到未配置；删除连接器
	root.must("DELETE", "/api/admin/vars/CRM_URL", "", 200, &cr)
	if c := cr.find("crm"); c.Loaded {
		t.Fatal("删除变量后应卸载")
	}
	root.must("DELETE", "/api/admin/connectors/crm", "", 200, &cr)
	root.must("DELETE", "/api/admin/connectors/crm", "", 404, nil)
	root.must("DELETE", "/api/admin/connectors/biz", "", 404, nil)
	if cr.find("crm") != nil {
		t.Fatal("删除后不应还在")
	}
	mu.Lock()
	for _, a := range gotAuth {
		if strings.Contains(a, "must-not-leak") {
			t.Fatal("进程环境变量泄露给了外部系统")
		}
	}
	mu.Unlock()

	var aud []struct {
		Action string `json:"action"`
		Detail string `json:"detail"`
	}
	root.must("GET", "/api/admin/audit", "", 200, &aud)
	seen := map[string]bool{}
	for _, e := range aud {
		seen[e.Action] = true
		if strings.Contains(e.Detail, "crm-token") {
			t.Fatalf("审计里有令牌：%+v", e)
		}
	}
	for _, want := range []string{"connector.create", "connector.update", "connector.delete", "connector.disable", "connector.enable", "settings.var", "settings.var_delete"} {
		if !seen[want] {
			t.Errorf("审计里缺少 %s", want)
		}
	}
}

func hasTool(tl []struct {
	Name      string `json:"name"`
	Connector string `json:"connector"`
}, name string) bool {
	for _, t := range tl {
		if t.Name == name {
			return true
		}
	}
	return false
}

// 容器部署：数据在 PostgreSQL，应用的数据目录每次都是空的。设置了 SECRET_KEY 就能解开已保存的密钥；
// 没设置时，在还没保存过密钥之前换数据目录不受影响，保存过之后启动会明确报错。
func TestSecretsWithPGAndStatelessContainer(t *testing.T) {
	dsn := freshDB(t)
	key := "test-secret-key-that-is-long-enough-1234"
	cfg := func(secretKey string) app.Config {
		return app.Config{ConfigDir: "../..", DataDir: t.TempDir(), Timezone: "Asia/Shanghai", LLMMode: "mock", DatabaseURL: dsn, EmbedDim: 512, MockBiz: true, PublicURL: "http://127.0.0.1:1", SecretKey: secretKey}
	}
	ctx := context.Background()

	// 没有 SECRET_KEY、也没保存过密钥：换数据目录照常启动
	a, err := app.New(ctx, cfg(""))
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	a, err = app.New(ctx, cfg(key))
	if err != nil {
		t.Fatalf("还没保存过密钥时应能换主密钥：%v", err)
	}
	if err := a.Settings.SetVar(ctx, "CRM_TOKEN", ptr("tok-123456789"), true, "test"); err != nil {
		t.Fatal(err)
	}
	a.Close()

	a, err = app.New(ctx, cfg(key))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := a.Settings.Lookup("CRM_TOKEN"); v != "tok-123456789" {
		t.Fatalf("同一个 SECRET_KEY、新的数据目录，应能解开：%q", v)
	}
	a.Close()

	if _, err := app.New(ctx, cfg("")); err == nil || !strings.Contains(err.Error(), "SECRET_KEY") {
		t.Fatalf("保存过密钥后没有 SECRET_KEY 应报错：%v", err)
	}
}

func ptr(s string) *string { return &s }
