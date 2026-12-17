package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestConversations(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.ws = "default"
	agentID := firstAgent(t, root)

	root.must("POST", "/api/conversations", `{"agent":"nope"}`, 400, nil)
	var cv conversation
	root.must("POST", "/api/conversations", `{"agent":"`+agentID+`"}`, 201, &cv)
	if cv.Title != "新对话" || cv.ID == "" {
		t.Fatalf("新建对话：%+v", cv)
	}

	msgs := `[{"role":"user","content":"出差住酒店一晚最多能报多少？","createdAt":"2026-12-17T10:00:00Z"},
		{"role":"assistant","content":"一线城市每晚不超过 500 元。[1]","runId":"r1","citations":[{"n":1,"title":"差旅制度","source":"travel.md","score":0.9,"text":"…"}],"tools":[{"id":"t1","tool":"search_kb"}],"feedback":1}]`
	var upd conversation
	root.must("PUT", "/api/conversations/"+cv.ID, `{"messages":`+msgs+`}`, 200, &upd)
	if upd.Title != "出差住酒店一晚最多能报多少？" || upd.Count != 2 || !strings.Contains(upd.Preview, "500") {
		t.Fatalf("保存后应自动起名并更新摘要：%+v", upd)
	}

	// 读回来的消息原样保留（包括引用、工具和反馈）
	var got conversation
	root.must("GET", "/api/conversations/"+cv.ID, "", 200, &got)
	var back []map[string]any
	json.Unmarshal(got.Messages, &back)
	if len(back) != 2 || back[1]["feedback"] != float64(1) || back[1]["citations"] == nil {
		t.Fatalf("消息没有原样保存：%s", got.Messages)
	}

	// 再建一个并置顶，列表里置顶的在前；按关键字搜索消息内容
	var cv2 conversation
	root.must("POST", "/api/conversations", `{"agent":"`+agentID+`","title":"VPN 问题"}`, 201, &cv2)
	root.must("PUT", "/api/conversations/"+cv.ID, `{"pinned":true}`, 200, nil)
	var list []conversation
	root.must("GET", "/api/conversations", "", 200, &list)
	if len(list) != 2 || list[0].ID != cv.ID || list[0].Messages != nil {
		t.Fatalf("列表顺序或内容不对：%+v", list)
	}
	root.must("GET", "/api/conversations?q=500", "", 200, &list)
	if len(list) != 1 || list[0].ID != cv.ID {
		t.Fatalf("按内容搜索：%+v", list)
	}

	// 改名、校验
	root.must("PUT", "/api/conversations/"+cv2.ID, `{"title":"  "}`, 400, nil)
	root.must("PUT", "/api/conversations/"+cv2.ID, `{"messages":[{"role":"system","content":"x"}]}`, 400, nil)
	root.must("PUT", "/api/conversations/"+cv2.ID, `{"messages":{"a":1}}`, 400, nil)
	root.must("PUT", "/api/conversations/"+cv2.ID, `{"title":"VPN 连不上"}`, 200, nil)
	big := `[{"role":"user","content":"` + strings.Repeat("长", maxConvBytes/3+10) + `"}]`
	if code := root.req("PUT", "/api/conversations/"+cv2.ID, `{"messages":`+big+`}`, nil); code != 400 {
		t.Fatalf("超大对话应拒绝：%d", code)
	}

	// 导出 Markdown
	resp := exportMD(t, root, cv.ID)
	for _, want := range []string{"# 出差住酒店一晚最多能报多少？", "**我**", "**智能体**", "500 元", "调用工具 `search_kb`", "[1] 差旅制度（travel.md）"} {
		if !strings.Contains(resp, want) {
			t.Errorf("导出缺少 %q：\n%s", want, resp)
		}
	}

	// 别人（即使是同空间的管理员）看不到、改不了、删不掉
	var bob struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/users", `{"email":"bob@corp.test","password":"init1234"}`, 201, &bob)
	root.must("POST", "/api/members", `{"email":"bob@corp.test","role":"admin"}`, 201, nil)
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"bob@corp.test","password":"init1234"}`, 200, nil)
	b.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"bob56789"}`, 200, nil)
	b.ws = "default"
	b.must("GET", "/api/conversations", "", 200, &list)
	if len(list) != 0 {
		t.Fatalf("bob 不该看到 root 的对话：%+v", list)
	}
	b.must("GET", "/api/conversations/"+cv.ID, "", 404, nil)
	b.must("PUT", "/api/conversations/"+cv.ID, `{"title":"x"}`, 404, nil)
	b.must("DELETE", "/api/conversations/"+cv.ID, "", 404, nil)

	root.must("DELETE", "/api/conversations/"+cv.ID, "", 200, nil)
	root.must("GET", "/api/conversations/"+cv.ID, "", 404, nil)
}

func firstAgent(t *testing.T, b *browser) string {
	t.Helper()
	var agents []struct {
		ID string `json:"id"`
	}
	b.must("GET", "/api/agents", "", 200, &agents)
	if len(agents) == 0 {
		t.Fatal("没有智能体")
	}
	return agents[0].ID
}

func exportMD(t *testing.T, b *browser, id string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", b.ts.URL+"/api/conversations/"+id+"/export", nil)
	req.Header.Set("X-Workspace", b.ws)
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("导出：%d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), data)
	}
	return string(data)
}
