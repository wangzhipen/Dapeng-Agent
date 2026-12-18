package server

import (
	"strings"
	"testing"
)

// TestKBDocumentAccess 检查文档可见范围：看不到的文档不出现在检索、列表、分块查看里，也不能被删除或覆盖。
func TestKBDocumentAccess(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	var ws struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/admin/workspaces", `{"name":"人力资源"}`, 201, &ws)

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
	carol := login("carol@corp.test", "viewer")
	dave := login("Dave@corp.test", "viewer")

	var salary struct {
		ID     string `json:"id"`
		Access *struct {
			MinRole string   `json:"minRole"`
			Users   []string `json:"users"`
		} `json:"access"`
	}
	alice.must("POST", "/api/kb/docs", `{"title":"薪酬制度","source":"hr/salary.md","text":"年度调薪按绩效系数计算，绩效系数 A 档上浮百分之十二。","access":{"minRole":"admin","users":[" DAVE@corp.test "]}}`, 201, &salary)
	if salary.Access == nil || salary.Access.MinRole != "admin" || len(salary.Access.Users) != 1 || salary.Access.Users[0] != "dave@corp.test" {
		t.Fatalf("导入时应设置可见范围：%+v", salary.Access)
	}
	alice.must("POST", "/api/kb/docs", `{"title":"请假制度","source":"hr/leave.md","text":"年假按工龄计算，满一年五天。"}`, 201, nil)

	type hitList struct {
		Hits []struct {
			Source string `json:"source"`
		} `json:"hits"`
	}
	sees := func(b *browser) bool {
		var h hitList
		b.must("POST", "/api/kb/search", `{"query":"绩效系数 调薪","topK":5}`, 200, &h)
		found := false
		for _, x := range h.Hits {
			if x.Source == "hr/salary.md" {
				found = true
			}
		}
		var dbg struct {
			Trace struct {
				Candidates []struct {
					Source string `json:"source"`
				} `json:"candidates"`
			} `json:"trace"`
		}
		b.must("POST", "/api/kb/debug", `{"query":"绩效系数 调薪"}`, 200, &dbg)
		inDebug := false
		for _, c := range dbg.Trace.Candidates {
			if c.Source == "hr/salary.md" {
				inDebug = true
			}
		}
		var docs struct {
			Documents []struct {
				ID string `json:"id"`
			} `json:"documents"`
		}
		b.must("GET", "/api/kb/docs", "", 200, &docs)
		listed := false
		for _, d := range docs.Documents {
			if d.ID == salary.ID {
				listed = true
			}
		}
		if found != listed || inDebug != listed {
			t.Fatalf("检索（%v）、检索调试（%v）和文档列表（%v）应一致", found, inDebug, listed)
		}
		return listed
	}

	if !sees(alice) || !sees(dave) {
		t.Fatal("管理员和指定人员应能看到")
	}
	if sees(bob) || sees(carol) {
		t.Fatal("其他人不应看到受限文档")
	}
	// 看不到的文档：分块、预览、删除都当作不存在，重新上传同名文档也不能覆盖
	bob.must("GET", "/api/kb/docs/"+salary.ID+"/chunks", "", 404, nil)
	bob.must("POST", "/api/kb/chunk-preview", `{"docId":"`+salary.ID+`"}`, 404, nil)
	bob.must("DELETE", "/api/kb/docs/"+salary.ID, "", 404, nil)
	if code := bob.req("POST", "/api/kb/docs", `{"title":"薪酬制度","source":"hr/salary.md","text":"被覆盖"}`, nil); code != 400 {
		t.Fatalf("不应能覆盖看不到的文档，得到 %d", code)
	}
	if !sees(dave) {
		t.Fatal("覆盖失败后原文档应保持不变")
	}
	// 只有空间管理员能改可见范围
	bob.must("PUT", "/api/kb/docs/"+salary.ID+"/access", `{}`, 403, nil)
	alice.must("PUT", "/api/kb/docs/"+salary.ID+"/access", `{"minRole":"boss"}`, 400, nil)
	alice.must("PUT", "/api/kb/docs/"+salary.ID+"/access", `{"users":["not-an-email"]}`, 400, nil)

	// 改成成员及以上：bob 能看到，只读成员 carol 和 dave 看不到
	alice.must("PUT", "/api/kb/docs/"+salary.ID+"/access", `{"minRole":"member"}`, 200, nil)
	if !sees(bob) || sees(carol) || sees(dave) {
		t.Fatal("成员及以上：bob 应能看到，只读成员看不到")
	}
	// 取消限制后所有人都能看到
	alice.must("PUT", "/api/kb/docs/"+salary.ID+"/access", `{}`, 200, nil)
	if !sees(carol) {
		t.Fatal("取消限制后所有人应能看到")
	}

	// 修改记录在审计日志里
	var audit []struct {
		Detail string `json:"detail"`
		Result string `json:"result"`
	}
	alice.must("GET", "/api/audit?action=kb.access", "", 200, &audit)
	var details []string
	for _, e := range audit {
		details = append(details, e.Result+":"+e.Detail)
	}
	got := strings.Join(details, " | ")
	for _, want := range []string{"ok:所有人可见", "ok:成员及以上", "failed:指定人员：not-an-email"} {
		if !strings.Contains(got, want) {
			t.Fatalf("审计日志应包含 %q：%s", want, got)
		}
	}
}
