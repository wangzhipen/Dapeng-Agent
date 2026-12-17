package server

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestConsoleContract 按前端 web/src/api.ts 里的类型，逐个调用控制台用到的接口，
// 确认状态码正常、前端读取的字段都在。前后端字段名一旦对不上，这里会先失败。
func TestConsoleContract(t *testing.T) {
	ts := newTestServer(t, "tk", "")
	call := func(method, path, body string) string {
		t.Helper()
		code, out := do(t, method, ts.URL+path, "tk", body)
		if code/100 != 2 {
			t.Fatalf("%s %s 返回 %d：%s", method, path, code, out)
		}
		return out
	}
	obj := func(name, body string, keys ...string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatalf("%s 不是 JSON 对象：%v %s", name, err, body)
		}
		for _, k := range keys {
			if _, ok := m[k]; !ok {
				t.Fatalf("%s 缺少字段 %q：%s", name, k, body)
			}
		}
		return m
	}
	first := func(name, body string, keys ...string) map[string]any {
		t.Helper()
		var list []json.RawMessage
		if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) == 0 {
			t.Fatalf("%s 应是非空数组：%v %s", name, err, body)
		}
		return obj(name+"[0]", string(list[0]), keys...)
	}

	obj("info", call("GET", "/api/info", ""), "mock", "model", "kb", "connectors", "tools", "agents", "workflows", "timezone")
	first("agents", call("GET", "/api/agents", ""), "id", "name", "description", "prompt", "tools", "examples")
	first("tools", call("GET", "/api/tools", ""), "name", "description", "risk", "connector")

	// 对话页：流式回答、写操作确认、反馈
	sse := call("POST", "/api/chat", `{"agent":"helpdesk","question":"帮我提一个工单：会议室投影仪坏了"}`)
	if !strings.Contains(sse, `"type":"confirm"`) {
		t.Fatalf("创建工单应先请求确认：%s", sse)
	}
	runID := ""
	for _, line := range strings.Split(sse, "\n") {
		if strings.HasPrefix(line, "data: ") {
			var ev struct {
				Type  string `json:"type"`
				RunID string `json:"runId"`
			}
			if json.Unmarshal([]byte(line[6:]), &ev) == nil && ev.RunID != "" {
				runID = ev.RunID
			}
		}
	}
	if runID == "" {
		t.Fatalf("SSE 事件里没有 runId：%s", sse)
	}
	if out := call("POST", "/api/runs/"+runID+"/confirm", `{"approve":true}`); !strings.Contains(out, `"type":"done"`) {
		t.Fatalf("确认后应完成：%s", out)
	}
	call("POST", "/api/runs/"+runID+"/feedback", `{"score":1}`)

	// 知识库页：列表、新增、上传、检索、删除
	kb := obj("kb docs", call("GET", "/api/kb/docs", ""), "documents", "info")
	b, _ := json.Marshal(kb["documents"])
	first("kb documents", string(b), "id", "title", "source", "chunks", "runes", "createdAt")
	added := obj("kb add", call("POST", "/api/kb/docs", `{"title":"测试文档","source":"test/doc.md","text":"# 测试\n\n打印机卡纸时先关机再取纸。"}`), "id")
	hits := obj("kb search", call("POST", "/api/kb/search", `{"query":"打印机卡纸","topK":3,"mode":"hybrid"}`), "hits", "durationMs")
	if h, _ := hits["hits"].([]any); len(h) == 0 {
		t.Fatal("检索没有命中新文档")
	} else {
		b, _ := json.Marshal(h[0])
		obj("hit", string(b), "n", "docId", "title", "source", "text", "score", "vector", "keyword")
	}
	call("DELETE", "/api/kb/docs/"+added["id"].(string), "")

	// 提示词页：新增版本、切换生效版本
	p := first("prompts", call("GET", "/api/prompts", ""), "id", "name", "description", "active", "versions")
	pid := p["id"].(string)
	call("POST", "/api/prompts/"+pid+"/versions", `{"version":"v9","note":"测试","system":"你是测试助手。"}`)
	call("POST", "/api/prompts/"+pid+"/active", `{"version":"v9"}`)
	if !strings.Contains(call("GET", "/api/prompts", ""), `"active":"v9"`) {
		t.Fatal("切换生效版本没有生效")
	}

	// 工作流页：定义、运行、审批、运行记录、定时任务
	first("workflows", call("GET", "/api/workflows", ""), "id", "name", "description", "inputs", "steps")
	run := obj("workflow run", call("POST", "/api/workflows/ticket-triage/run", `{"inputs":{"ticket_id":"T-1003"}}`), "id", "workflow", "status", "inputs", "steps", "trigger", "createdAt")
	if run["status"] != "waiting_approval" {
		t.Fatalf("高优先级工单应停在审批：%v", run["status"])
	}
	id := run["id"].(string)
	obj("workflow get", call("GET", "/api/workflow-runs/"+id, ""), "id", "status", "steps")
	done := obj("approve", call("POST", "/api/workflow-runs/"+id+"/approve", `{"approve":true,"note":"同意"}`), "status")
	if done["status"] != "succeeded" {
		t.Fatalf("审批后应成功：%v", done["status"])
	}
	first("workflow runs", call("GET", "/api/workflow-runs", ""), "id", "workflow", "status", "createdAt")
	first("jobs", call("GET", "/api/automation/jobs", ""), "workflow", "schedule", "nextRun")

	// 评测页
	first("eval cases", call("GET", "/api/eval/cases", ""), "id", "agent", "question", "expect")
	sum := obj("eval run", call("POST", "/api/eval/run", `{"versions":["v2"]}`), "summaries")
	b, _ = json.Marshal(sum["summaries"].([]any)[0])
	obj("summary", string(b), "promptVersion", "model", "cases", "passRate", "avgScore", "metrics", "avgLatencyMs", "avgTokens", "results")
	first("retrieval", call("POST", "/api/eval/retrieval", `{"k":3}`), "mode", "recallAtK", "mrr", "k")

	// 观测页
	tr := first("traces", call("GET", "/api/traces?limit=100&kind=chat", ""), "id", "kind", "agent", "model", "question", "answer", "status", "steps", "tokens", "durationMs", "citations", "feedback", "startedAt")
	obj("trace get", call("GET", "/api/traces/"+tr["id"].(string), ""), "id", "steps")
	obj("metrics", call("GET", "/api/metrics", ""), "runs", "successRate", "avgLatencyMs", "p95LatencyMs", "avgTokens", "totalTokens", "withCitationRate", "feedbackCount", "positiveRate", "tools", "byAgent")
}
