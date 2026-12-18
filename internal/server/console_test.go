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
	if strings.Contains(sse, `"similar"`) {
		t.Fatalf("投影仪的工单不应提示重复：%s", sse)
	}
	// 报的故障和已有的未关闭工单相同：确认卡片上列出相似工单（示例数据里有 T-1001「VPN 连不上」）
	if dup := call("POST", "/api/chat", `{"agent":"helpdesk","question":"帮我提一个工单：VPN 连不上，一直提示认证失败"}`); !strings.Contains(dup, `"similar":[{"id":"T-1001"`) {
		t.Fatalf("应提示相似的未关闭工单 T-1001：%s", dup)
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
	first("kb doc chunks", call("GET", "/api/kb/docs/"+added["id"].(string)+"/chunks", ""), "id", "index", "heading", "text")
	call("DELETE", "/api/kb/docs/"+added["id"].(string), "")

	// 知识库页：检索调试、切分预览、检索配置
	dbg := obj("kb debug", call("POST", "/api/kb/debug", `{"query":"发布窗口","rerank":"local"}`), "hits", "trace")
	b, _ = json.Marshal(dbg["trace"])
	tr0 := obj("trace", string(b), "query", "tokens", "mode", "topK", "recall", "minScore", "rerank", "reranker", "embedder", "store", "stages", "candidates")
	b, _ = json.Marshal(tr0["stages"])
	first("trace stages", string(b), "name", "ms", "count")
	b, _ = json.Marshal(tr0["candidates"])
	first("trace candidates", string(b), "chunkId", "docId", "title", "source", "text", "vectorRank", "vector", "keywordRank", "bm25", "rrf", "fusionRank", "coverage", "score", "rerankRank", "finalRank", "matched")
	pv := obj("chunk preview", call("POST", "/api/kb/chunk-preview", `{"text":"# 标题\n\n## 小节\n第一句。第二句。","chunk":{"strategy":"heading","maxRunes":360,"overlap":60}}`), "chunk", "pieces", "count", "avgRunes", "maxRunes", "minRunes", "sourceRunes")
	b, _ = json.Marshal(pv["pieces"])
	first("chunk pieces", string(b), "text", "runes")
	kc := obj("kb config", call("GET", "/api/kb/config", ""), "chunk", "mode", "topK", "rerank", "candidates", "minScore", "strategies", "rerankModes", "chatModel", "embedder", "store", "docsWithoutSource")
	b, _ = json.Marshal(kc["chunk"])
	obj("kb config chunk", string(b), "strategy", "maxRunes", "overlap")
	obj("kb config save", call("PUT", "/api/kb/config", `{"chunk":{"strategy":"heading","maxRunes":360,"overlap":60},"mode":"hybrid","topK":4,"rerank":"none","candidates":20}`), "config", "chunkChanged")
	obj("kb reindex", call("POST", "/api/kb/reindex", ""), "chunk", "rebuilt", "missing", "chunks")

	// 提示词页：新增版本、切换生效版本
	p := first("prompts", call("GET", "/api/prompts", ""), "id", "name", "description", "active", "versions")
	pid := p["id"].(string)
	call("POST", "/api/prompts/"+pid+"/versions", `{"version":"v9","note":"测试","system":"你是测试助手。"}`)
	call("POST", "/api/prompts/"+pid+"/active", `{"version":"v9"}`)
	if !strings.Contains(call("GET", "/api/prompts", ""), `"active":"v9"`) {
		t.Fatal("切换生效版本没有生效")
	}

	// 提示词页：版本对比
	obj("prompt diff", call("GET", "/api/prompts/assistant/diff?from=v1&to=v2", ""), "from", "to", "system", "user", "added", "removed")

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
	sum := obj("eval run", call("POST", "/api/eval/run", `{"versions":["v2"]}`), "id", "summaries", "best")
	b, _ = json.Marshal(sum["summaries"].([]any)[0])
	obj("summary", string(b), "promptVersion", "model", "cases", "passRate", "avgScore", "metrics", "avgLatencyMs", "avgTokens", "results")
	ret := obj("retrieval", call("POST", "/api/eval/retrieval", `{"k":3}`), "id", "results", "best")
	b, _ = json.Marshal(ret["results"])
	first("retrieval results", string(b), "label", "mode", "rerank", "recallAtK", "hitAt1", "mrr", "evidenceRecall", "k", "perCase")

	first("eval sets", call("GET", "/api/eval/sets", ""), "name", "cases", "retrievalCases")
	ch := obj("chunking", call("POST", "/api/eval/chunking", `{"set":"retrieval","chunks":[{"strategy":"fixed","maxRunes":300,"overlap":30}]}`), "id", "results", "best")
	b, _ = json.Marshal(ch["results"])
	first("chunking results", string(b), "chunk", "label", "chunks", "avgRunes", "buildMs", "recallAtK", "hitAt1", "mrr", "perCase")
	exp := first("experiments", call("GET", "/api/eval/experiments", ""), "id", "kind", "createdAt", "actor", "set", "model", "labels", "best", "bestValue", "metric")
	obj("experiment", call("GET", "/api/eval/experiments/"+exp["id"].(string), ""), "id", "kind", "chunking")
	b, _ = json.Marshal(obj("prompt experiment", call("GET", "/api/eval/experiments/"+sum["id"].(string), ""), "prompts", "markdown")["prompts"])
	first("prompt experiment summaries", string(b), "promptVersion", "avgScore", "results")

	// 观测页
	tr := first("traces", call("GET", "/api/traces?limit=100&kind=chat", ""), "id", "kind", "agent", "model", "question", "answer", "status", "steps", "tokens", "durationMs", "citations", "feedback", "startedAt")
	obj("trace get", call("GET", "/api/traces/"+tr["id"].(string), ""), "id", "steps")
	obj("metrics", call("GET", "/api/metrics", ""), "runs", "successRate", "avgLatencyMs", "p95LatencyMs", "avgTokens", "totalTokens", "withCitationRate", "feedbackCount", "positiveRate", "tools", "byAgent")
}

// TestConsoleContractAccounts 覆盖登录、成员、审计、平台管理、账号设置页用到的接口和字段。
func TestConsoleContractAccounts(t *testing.T) {
	ts, _ := newAccountServer(t)
	b := newBrowser(t, ts)
	var me map[string]any
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, &me)
	has := func(name string, m map[string]any, keys ...string) {
		t.Helper()
		for _, k := range keys {
			if _, ok := m[k]; !ok {
				t.Fatalf("%s 缺少字段 %q：%v", name, k, m)
			}
		}
	}
	at0 := func(name string, v any) map[string]any {
		t.Helper()
		list, _ := v.([]any)
		if len(list) == 0 {
			t.Fatalf("%s 应是非空数组：%v", name, v)
		}
		return list[0].(map[string]any)
	}
	has("me", me, "user", "via", "workspaces", "defaultWorkspace")
	has("me.user", me["user"].(map[string]any), "id", "email", "name", "superAdmin", "disabled", "mustChangePassword", "createdAt")
	has("me.workspaces[0]", at0("me.workspaces", me["workspaces"]), "id", "name", "createdAt", "role")
	b.must("GET", "/api/me", "", 200, &me)

	var info map[string]any
	b.must("GET", "/api/info", "", 200, &info)
	has("info", info, "workspace", "role", "storage")

	var members map[string]any
	b.must("GET", "/api/members", "", 200, &members)
	has("members", members, "members")
	has("members[0]", at0("members", members["members"]), "id", "email", "name", "role", "addedAt")

	var key map[string]any
	b.must("POST", "/api/me/keys", `{"name":"合约测试"}`, 201, &key)
	has("key create", key, "token", "key")
	var keys []any
	b.must("GET", "/api/me/keys", "", 200, &keys)
	has("keys[0]", at0("keys", keys), "id", "name", "prefix", "createdAt")

	var users, workspaces, audit []any
	b.must("POST", "/api/admin/workspaces", `{"name":"合约测试空间"}`, 201, nil)
	b.must("GET", "/api/admin/users", "", 200, &users)
	has("admin users[0]", at0("users", users), "id", "email", "name", "superAdmin", "disabled", "mustChangePassword", "createdAt")
	b.must("GET", "/api/admin/workspaces", "", 200, &workspaces)
	has("admin workspaces[0]", at0("workspaces", workspaces), "id", "name", "createdAt", "members")
	b.must("GET", "/api/admin/audit?limit=300&action=", "", 200, &audit)
	has("admin audit[0]", at0("audit", audit), "id", "time", "workspace", "actorId", "actor", "action", "result")
	b.must("POST", "/api/kb/docs", `{"title":"合约","source":"c.md","text":"合约测试文本内容"}`, 201, nil)
	b.must("GET", "/api/audit?limit=300&action=kb.", "", 200, &audit)
	if e := at0("audit", audit); e["action"] != "kb.add" {
		t.Fatalf("按动作筛选：%v", e)
	}

	// 平台配置页面（Settings.tsx）用到的字段
	var model map[string]any
	b.must("GET", "/api/admin/settings/model", "", 200, &model)
	has("model", model, "provider", "baseUrl", "model", "embedModel", "embedBaseUrl", "embedDim", "apiKeyHint", "embedApiKeyHint", "rerankApiKeyHint", "source", "running", "runningEmbedder", "embedPending", "providers")
	var check map[string]any
	b.must("POST", "/api/admin/settings/model/test", `{"provider":"mock"}`, 200, &check)
	has("model check", check, "ok", "latencyMs", "embedOk", "rerankOk")
	var conns map[string]any
	b.must("PUT", "/api/admin/vars/CONTRACT_VAR", `{"value":"v","secret":true}`, 200, &conns)
	has("connectors", conns, "connectors", "vars", "example")
	has("connectors[0]", at0("connectors", conns["connectors"]), "name", "description", "source", "disabled", "loaded", "tools")
	has("vars[0]", at0("vars", conns["vars"]), "name", "secret", "hint", "updatedAt", "updatedBy")
	var cchk map[string]any
	b.must("POST", "/api/admin/connectors/biz/test", "", 200, &cchk)
	has("connector check", cchk, "ok", "latencyMs")
	if cchk["ok"] != true {
		t.Fatalf("内置模拟业务系统应能连通：%v", cchk)
	}
}
