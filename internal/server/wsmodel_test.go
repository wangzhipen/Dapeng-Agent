package server

import (
	"context"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/settings"
)

// 空间可以单独配置对话模型：只影响本空间，调不通不保存，删除后跟随平台，重启后还在。
func TestWorkspaceModel(t *testing.T) {
	dataDir := t.TempDir()
	ts, a := newAccountServerDB(t, "", dataDir)
	fake := newFakeLLM(t, "sk-fin-1234")
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"财务部"}`, 201, &ws)

	type view struct {
		Custom     bool   `json:"custom"`
		Running    string `json:"running"`
		Platform   string `json:"platform"`
		APIKeyHint string `json:"apiKeyHint"`
	}
	var v view
	root.ws = ws.ID
	root.must("GET", "/api/workspace/model", "", 200, &v)
	if v.Custom || v.Running != "mock" || v.Platform != "mock" {
		t.Fatalf("初始跟随平台：%+v", v)
	}
	// 调不通（密钥错）不保存
	root.must("PUT", "/api/workspace/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fin-chat","apiKey":"sk-wrong"}`, 400, nil)
	root.must("GET", "/api/workspace/model", "", 200, &v)
	if v.Custom {
		t.Fatalf("调不通不应保存：%+v", v)
	}
	root.must("PUT", "/api/workspace/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fin-chat","apiKey":"sk-fin-1234"}`, 200, &v)
	if !v.Custom || v.Running != "openai:fin-chat" || v.APIKeyHint != "已设置（…1234）" {
		t.Fatalf("保存后本空间立即使用：%+v", v)
	}
	var info struct {
		Mock  bool   `json:"mock"`
		Model string `json:"model"`
	}
	root.must("GET", "/api/info", "", 200, &info)
	if info.Mock || info.Model != "openai:fin-chat" {
		t.Fatalf("本空间 info：%+v", info)
	}
	root.must("POST", "/api/chat", `{"agent":"helpdesk","question":"你好"}`, 200, nil)
	paths, auths := fake.calls()
	if paths[len(paths)-1] != "/v1/chat/completions" || auths[len(auths)-1] != "Bearer sk-fin-1234" {
		t.Fatalf("本空间的对话应发到空间的模型：%v", paths)
	}
	// 默认空间不受影响
	root.ws = "default"
	root.must("GET", "/api/info", "", 200, &info)
	if !info.Mock || info.Model != "mock" {
		t.Fatalf("别的空间应仍跟随平台：%+v", info)
	}
	// 只改模型名、不填密钥：沿用原密钥
	root.ws = ws.ID
	root.must("PUT", "/api/workspace/model", `{"provider":"custom","baseUrl":"`+fake.URL+`/v1","model":"fin-chat-2"}`, 200, &v)
	if v.Running != "openai:fin-chat-2" || v.APIKeyHint != "已设置（…1234）" {
		t.Fatalf("不填密钥应沿用：%+v", v)
	}
	// 普通成员不能看也不能改
	root.must("POST", "/api/admin/users", `{"email":"m@corp.test","password":"init1234","workspace":"`+ws.ID+`","role":"member"}`, 201, nil)
	m := newBrowser(t, ts)
	m.must("POST", "/api/auth/login", `{"email":"m@corp.test","password":"init1234"}`, 200, nil)
	m.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"member999"}`, 200, nil)
	m.ws = ws.ID
	m.must("GET", "/api/workspace/model", "", 403, nil)
	m.must("PUT", "/api/workspace/model", `{"provider":"mock"}`, 403, nil)

	// 重启后还在，密钥能解开
	a.Close()
	a2, err := app.New(context.Background(), app.Config{ConfigDir: "../..", DataDir: dataDir, Timezone: "Asia/Shanghai", LLMMode: "mock", MockBiz: true, PublicURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := a2.Runtime(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Model.Name() != "openai:fin-chat-2" {
		t.Fatalf("重启后：%s", rt.Model.Name())
	}
	// 改回跟随平台
	if err := a2.ApplyWorkspaceModel(context.Background(), ws.ID, nil, "t"); err != nil || rt.Model.Name() != "mock" {
		t.Fatalf("改回跟随平台：%v %s", err, rt.Model.Name())
	}
	// 跟随平台时，平台改了模型本空间也跟着变
	a2.Model.Set(app.BuildChat(fakeModel(fake.URL), 0))
	if !strings.HasPrefix(rt.Model.Name(), "openai:") {
		t.Fatalf("应跟随平台：%s", rt.Model.Name())
	}
	a2.Close()
}

func fakeModel(url string) settings.Model {
	return settings.Model{Provider: "custom", BaseURL: url + "/v1", Model: "plat", APIKey: "k"}
}
