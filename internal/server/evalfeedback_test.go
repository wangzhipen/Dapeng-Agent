package server

import (
	"encoding/json"
	"strings"
	"testing"
)

// 差评自动进入待补评测清单，补上期望后成为评测集 feedback，可以直接跑评测。
func TestFeedbackToEval(t *testing.T) {
	ts := newTestServer(t, "tk", "")
	call := func(method, path, body string, want int) string {
		t.Helper()
		code, out := do(t, method, ts.URL+path, "tk", body)
		if code != want {
			t.Fatalf("%s %s 返回 %d，期望 %d：%s", method, path, code, want, out)
		}
		return out
	}
	runID := func(sse string) string {
		for _, line := range strings.Split(sse, "\n") {
			var ev struct {
				RunID string `json:"runId"`
			}
			if strings.HasPrefix(line, "data: ") && json.Unmarshal([]byte(line[6:]), &ev) == nil && ev.RunID != "" {
				return ev.RunID
			}
		}
		t.Fatalf("没有 runId：%s", sse)
		return ""
	}

	bad := runID(call("POST", "/api/chat", `{"agent":"helpdesk","question":"出差住宿标准是多少？"}`, 200))
	good := runID(call("POST", "/api/chat", `{"agent":"helpdesk","question":"年假有几天？"}`, 200))
	call("POST", "/api/runs/"+bad+"/feedback", `{"score":-1,"note":"没说一线城市"}`, 200)
	call("POST", "/api/runs/"+good+"/feedback", `{"score":1}`, 200)

	var list []feedbackCase
	_ = json.Unmarshal([]byte(call("GET", "/api/eval/feedback", "", 200)), &list)
	if len(list) != 1 || list[0].ID != bad || list[0].Status != "pending" || list[0].Note != "没说一线城市" || list[0].Answer == "" {
		t.Fatalf("差评应自动进入待补清单（好评不进）：%+v", list)
	}
	// 重复点差评不重复加；也可以手动把好评的对话加进来
	call("POST", "/api/runs/"+bad+"/feedback", `{"score":-1}`, 200)
	call("POST", "/api/eval/feedback", `{"traceId":"`+good+`"}`, 200)
	call("POST", "/api/eval/feedback", `{"traceId":"nope"}`, 404)
	_ = json.Unmarshal([]byte(call("GET", "/api/eval/feedback", "", 200)), &list)
	if len(list) != 2 {
		t.Fatalf("应有 2 条：%+v", list)
	}

	// 还没补期望：评测集 feedback 不出现，也不能跑
	if strings.Contains(call("GET", "/api/eval/sets", "", 200), `"feedback"`) {
		t.Fatal("没有补全的用例时不应出现 feedback 评测集")
	}
	call("POST", "/api/eval/run", `{"set":"feedback"}`, 400)

	// 期望不能全空
	call("PUT", "/api/eval/feedback/"+bad, `{"expect":{"keywords":["  "]}}`, 400)
	call("PUT", "/api/eval/feedback/"+bad, `{"expect":{"keywords":["500"],"sources":["finance/expense-policy.md"],"citation":true}}`, 200)
	if !strings.Contains(call("GET", "/api/eval/sets", "", 200), `{"name":"feedback","cases":1,"retrievalCases":1}`) {
		t.Fatal("补全后应出现 feedback 评测集")
	}
	var cases []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	}
	_ = json.Unmarshal([]byte(call("GET", "/api/eval/cases?set=feedback", "", 200)), &cases)
	if len(cases) != 1 || cases[0].ID != "fb-"+bad || cases[0].Question != "出差住宿标准是多少？" {
		t.Fatalf("feedback 用例：%+v", cases)
	}
	out := call("POST", "/api/eval/run", `{"set":"feedback"}`, 200)
	if !strings.Contains(out, `"cases":1`) {
		t.Fatalf("应能跑 feedback 评测集：%s", out)
	}

	call("DELETE", "/api/eval/feedback/"+good, "", 200)
	_ = json.Unmarshal([]byte(call("GET", "/api/eval/feedback", "", 200)), &list)
	if len(list) != 1 {
		t.Fatalf("删除后应剩 1 条：%+v", list)
	}
}
