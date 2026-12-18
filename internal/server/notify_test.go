package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestNotifyChannelsAndWorkflowEvents：管理员配置通知渠道，工作流的「发送通知」节点、等待审批和运行失败都能推送过去。
func TestNotifyChannelsAndWorkflowEvents(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
	}))
	defer hook.Close()
	waitFor := func(n int) []map[string]any {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			mu.Lock()
			if len(got) >= n {
				out := append([]map[string]any(nil), got...)
				mu.Unlock()
				return out
			}
			mu.Unlock()
		}
		t.Fatalf("等了 5 秒只收到 %d 条通知，期望 %d 条", len(got), n)
		return nil
	}

	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.ws = "default"

	var ch struct {
		ID      string `json:"id"`
		URLHint string `json:"urlHint"`
	}
	root.must("POST", "/api/notify/channels", `{"name":"值班群","type":"wecom","url":"https://example.com/x","events":["failed"]}`, 400, nil)
	root.must("POST", "/api/notify/channels", `{"name":"值班群","type":"webhook","url":"`+hook.URL+`/hook?token=supersecret99","events":["approval","failed"]}`, 201, &ch)
	var list struct {
		Channels []map[string]any `json:"channels"`
	}
	root.must("GET", "/api/notify/channels", "", 200, &list)
	raw, _ := json.Marshal(list)
	if len(list.Channels) != 1 || strings.Contains(string(raw), "supersecret") || strings.Contains(string(raw), "urlSealed") {
		t.Fatalf("列表里不能有完整地址：%s", raw)
	}
	root.must("POST", "/api/notify/channels/"+ch.ID+"/test", "", 200, nil)
	if m := waitFor(1)[0]; m["title"] != "Dapeng Agent 测试消息" {
		t.Fatalf("测试消息：%+v", m)
	}

	// 「发送通知」节点：渠道不存在时校验通过但运行失败；失败事件也推送到渠道
	wf := `{"id":"notify-demo","name":"通知演示","steps":[
		{"id":"s","type":"set","vars":{"n":"3"}},
		{"id":"tell","type":"notify","channel":"` + ch.ID + `","title":"今日待办","message":"还有 {{steps.s.n}} 个工单没处理"},
		{"id":"fin","type":"end"}]}`
	root.must("POST", "/api/workflows", `{"definition":`+wf+`}`, 201, nil)
	root.must("POST", "/api/workflows/notify-demo/run", `{"inputs":{}}`, 200, nil)
	if m := waitFor(2)[1]; m["title"] != "今日待办" || m["text"] != "还有 3 个工单没处理" || m["workflow"] != "notify-demo" {
		t.Fatalf("节点发送的消息不对：%+v", m)
	}

	bad := `{"id":"notify-bad","name":"坏渠道","steps":[{"id":"tell","type":"notify","channel":"nc_missing","message":"hi"}]}`
	root.must("POST", "/api/workflows", `{"definition":`+bad+`}`, 201, nil)
	root.must("POST", "/api/workflows/notify-bad/run", `{"inputs":{}}`, 200, nil)
	if m := waitFor(3)[2]; m["event"] != "failed" || !strings.Contains(m["title"].(string), "运行失败：坏渠道") || !strings.Contains(m["text"].(string), "通知渠道不存在") {
		t.Fatalf("运行失败应推送：%+v", m)
	}

	// 等待审批推送；没订阅「运行完成」，所以审批通过后跑完不会再推
	appr := `{"id":"notify-approve","name":"要审批","steps":[{"id":"ok","type":"approval","message":"请确认发布"},{"id":"fin","type":"end"}]}`
	root.must("POST", "/api/workflows", `{"definition":`+appr+`}`, 201, nil)
	var run struct {
		ID string `json:"id"`
	}
	root.must("POST", "/api/workflows/notify-approve/run", `{"inputs":{}}`, 200, &run)
	m := waitFor(4)[3]
	if m["event"] != "approval" || !strings.Contains(m["text"].(string), "请确认发布") || m["runId"] != run.ID || !strings.Contains(m["link"].(string), "#/workflows") {
		t.Fatalf("等待审批应推送：%+v", m)
	}
	root.must("POST", "/api/workflow-runs/"+run.ID+"/approve", `{"approve":true}`, 200, nil)
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n != 4 {
		t.Fatalf("没订阅运行完成，不应再推送，实际 %d 条", n)
	}

	// 删除后渠道没了，测试发送返回 404
	root.must("DELETE", "/api/notify/channels/"+ch.ID, "", 200, nil)
	root.must("POST", "/api/notify/channels/"+ch.ID+"/test", "", 404, nil)
}
