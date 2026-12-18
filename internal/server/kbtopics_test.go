package server

import (
	"slices"
	"testing"
)

// TestKBDocumentTopics 检查文档分类：导入时设置、管理员补充、成员不能改、文档列表里返回。
func TestKBDocumentTopics(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"运维"}`, 201, &ws)
	login := func(email, role string) *browser {
		root.must("POST", "/api/admin/users", `{"email":"`+email+`","password":"init1234","workspace":"`+ws.ID+`","role":"`+role+`"}`, 201, nil)
		b := newBrowser(t, ts)
		b.must("POST", "/api/auth/login", `{"email":"`+email+`","password":"init1234"}`, 200, nil)
		b.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"changed123"}`, 200, nil)
		b.ws = ws.ID
		return b
	}
	alice := login("alice@corp.test", "admin")
	bob := login("bob@corp.test", "member")

	type doc struct {
		ID     string   `json:"id"`
		Source string   `json:"source"`
		Topics []string `json:"topics"`
		Extra  []string `json:"extraTopics"`
	}
	var d doc
	bob.must("POST", "/api/kb/docs", `{"title":"磁盘处理","source":"disk.md","text":"磁盘超过 90% 先清理日志。","topics":["Ops"," db "]}`, 201, &d)
	if !slices.Equal(d.Topics, []string{"ops", "db"}) {
		t.Fatalf("导入时应设置分类：%+v", d)
	}
	bob.must("POST", "/api/kb/docs", `{"title":"坏分类","source":"bad.md","text":"x","topics":["a/b"]}`, 400, nil)
	bob.must("PUT", "/api/kb/docs/"+d.ID+"/topics", `{"topics":["hr"]}`, 403, nil)

	var got struct {
		Topics []string `json:"topics"`
		Extra  []string `json:"extraTopics"`
	}
	alice.must("PUT", "/api/kb/docs/"+d.ID+"/topics", `{"topics":["ops","运维"]}`, 200, &got)
	if !slices.Equal(got.Extra, []string{"ops", "运维"}) {
		t.Fatalf("补充分类不对：%+v", got)
	}
	alice.must("PUT", "/api/kb/docs/nope/topics", `{"topics":["x"]}`, 404, nil)

	var list struct {
		Documents []doc `json:"documents"`
	}
	bob.must("GET", "/api/kb/docs", "", 200, &list)
	if len(list.Documents) != 1 || !slices.Equal(list.Documents[0].Topics, []string{"ops", "运维"}) {
		t.Fatalf("文档列表应返回分类：%+v", list)
	}
}
