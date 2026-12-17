package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeBody(t *testing.T, body string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("解析响应失败 %v：%s", err, body)
	}
}

func TestKnowledgeDebugAndChunkPreview(t *testing.T) {
	ts := newTestServer(t, "tok", "")
	code, body := do(t, "POST", ts.URL+"/api/kb/debug", "tok", `{"query":"发布窗口是什么时候","topK":3,"rerank":"local"}`)
	if code != 200 {
		t.Fatalf("检索调试：%d %s", code, body)
	}
	var dbg struct {
		Hits  []struct{ Source string } `json:"hits"`
		Trace struct {
			Mode       string                  `json:"mode"`
			Reranker   string                  `json:"reranker"`
			Stages     []struct{ Name string } `json:"stages"`
			Candidates []struct {
				Source     string `json:"source"`
				FusionRank int    `json:"fusionRank"`
				FinalRank  int    `json:"finalRank"`
				Dropped    string `json:"dropped"`
			} `json:"candidates"`
		} `json:"trace"`
	}
	decodeBody(t, body, &dbg)
	if len(dbg.Hits) == 0 || dbg.Hits[0].Source != "ops/release-process.md" {
		t.Fatalf("检索调试的首条结果不对：%+v", dbg.Hits)
	}
	if dbg.Trace.Mode != "hybrid" || dbg.Trace.Reranker == "" || len(dbg.Trace.Stages) < 4 {
		t.Fatalf("检索过程不完整：%+v", dbg.Trace)
	}
	final, dropped := 0, 0
	for _, c := range dbg.Trace.Candidates {
		if c.FinalRank > 0 {
			final++
		} else if c.Dropped != "" {
			dropped++
		}
	}
	if final != len(dbg.Hits) || dropped == 0 {
		t.Fatalf("候选里应标出入选 %d 条和落选原因：入选 %d，落选 %d", len(dbg.Hits), final, dropped)
	}

	text := "# 报销\n\n## 差旅\n出差伙食补贴每天 100 元。住宿按城市分档。\n\n## 招待\n招待费需要事先审批。超过 2000 元要总监签字。"
	for _, strategy := range []string{"heading", "sentence", "fixed"} {
		req, _ := json.Marshal(map[string]any{"text": text, "chunk": map[string]any{"strategy": strategy, "maxRunes": 60, "overlap": 10}})
		code, body := do(t, "POST", ts.URL+"/api/kb/chunk-preview", "tok", string(req))
		if code != 200 || !strings.Contains(body, "伙食补贴") {
			t.Fatalf("切分预览 %s：%d %s", strategy, code, body)
		}
	}
	if code, _ := do(t, "POST", ts.URL+"/api/kb/chunk-preview", "tok", `{"text":"x","chunk":{"strategy":"magic","maxRunes":300}}`); code != 400 {
		t.Fatalf("未知切分策略应返回 400，得到 %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/api/kb/chunk-preview", "tok", `{"text":"x","chunk":{"strategy":"fixed","maxRunes":10}}`); code != 400 {
		t.Fatalf("块太小应返回 400，得到 %d", code)
	}

	var docs struct {
		Documents []struct {
			ID     string `json:"id"`
			Source string `json:"source"`
		} `json:"documents"`
	}
	_, body = do(t, "GET", ts.URL+"/api/kb/docs", "tok", "")
	decodeBody(t, body, &docs)
	if len(docs.Documents) == 0 {
		t.Fatal("示例知识库为空")
	}
	if code, body := do(t, "GET", ts.URL+"/api/kb/docs/"+docs.Documents[0].ID+"/chunks", "tok", ""); code != 200 || !strings.Contains(body, "text") || strings.Contains(body, `"vector"`) {
		t.Fatalf("文档分块：%d %s", code, body)
	}
	if code, _ := do(t, "GET", ts.URL+"/api/kb/docs/nope/chunks", "tok", ""); code != 404 {
		t.Fatalf("不存在的文档应返回 404，得到 %d", code)
	}
}

func TestKnowledgeConfigAndReindex(t *testing.T) {
	ts := newTestServer(t, "tok", "")
	var view struct {
		Chunk       struct{ Strategy string } `json:"chunk"`
		Mode        string                    `json:"mode"`
		Strategies  []string                  `json:"strategies"`
		RerankModes []string                  `json:"rerankModes"`
		Missing     int                       `json:"docsWithoutSource"`
	}
	code, body := do(t, "GET", ts.URL+"/api/kb/config", "tok", "")
	if code != 200 {
		t.Fatalf("读取检索配置：%d %s", code, body)
	}
	decodeBody(t, body, &view)
	if view.Chunk.Strategy != "heading" || view.Mode != "hybrid" || len(view.Strategies) != 3 || len(view.RerankModes) < 3 || view.Missing != 0 {
		t.Fatalf("默认检索配置不对：%+v", view)
	}

	if code, _ := do(t, "PUT", ts.URL+"/api/kb/config", "tok", `{"chunk":{"strategy":"heading","maxRunes":360,"overlap":60},"mode":"hybrid","topK":99,"rerank":"none","candidates":20}`); code != 400 {
		t.Fatalf("TopK 越界应返回 400，得到 %d", code)
	}
	code, body = do(t, "PUT", ts.URL+"/api/kb/config", "tok", `{"chunk":{"strategy":"sentence","maxRunes":200,"overlap":20},"mode":"hybrid","topK":3,"rerank":"local","candidates":12,"reindex":true}`)
	if code != 200 {
		t.Fatalf("保存检索配置：%d %s", code, body)
	}
	var saved struct {
		ChunkChanged bool `json:"chunkChanged"`
		Reindex      struct {
			Rebuilt []string `json:"rebuilt"`
			Missing []string `json:"missing"`
			Chunks  int      `json:"chunks"`
		} `json:"reindex"`
	}
	decodeBody(t, body, &saved)
	if !saved.ChunkChanged || len(saved.Reindex.Rebuilt) == 0 || len(saved.Reindex.Missing) != 0 || saved.Reindex.Chunks == 0 {
		t.Fatalf("改切分后应重建全部文档：%+v", saved)
	}
	// 新配置成为检索默认值：不传 topK 时按 3 条返回
	code, body = do(t, "POST", ts.URL+"/api/kb/search", "tok", `{"query":"出差伙食补贴每天多少"}`)
	var hits struct {
		Hits []struct {
			Rerank *float64 `json:"rerank"`
		} `json:"hits"`
	}
	decodeBody(t, body, &hits)
	if code != 200 || len(hits.Hits) == 0 || len(hits.Hits) > 3 || hits.Hits[0].Rerank == nil {
		t.Fatalf("检索应按保存的配置（Top3、本地重排）执行：%d %s", code, body)
	}
	if code, body := do(t, "POST", ts.URL+"/api/kb/reindex", "tok", ""); code != 200 || !strings.Contains(body, `"strategy":"sentence","maxRunes":200`) {
		t.Fatalf("手动重建：%d %s", code, body)
	}
}

func TestKnowledgeConfigNeedsAdmin(t *testing.T) {
	ts, _ := newAccountServer(t)
	root := newBrowser(t, ts)
	root.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	root.ws = "default"
	root.must("POST", "/api/admin/users", `{"email":"mia@corp.test","password":"init1234","workspace":"default","role":"member"}`, 201, nil)

	mia := newBrowser(t, ts)
	mia.must("POST", "/api/auth/login", `{"email":"mia@corp.test","password":"init1234"}`, 200, nil)
	mia.must("POST", "/api/me/password", `{"oldPassword":"init1234","newPassword":"mia567890"}`, 200, nil)
	mia.ws = "default"
	mia.must("GET", "/api/kb/config", "", 200, nil)
	mia.must("POST", "/api/kb/debug", `{"query":"发布窗口"}`, 200, nil)
	mia.must("PUT", "/api/kb/config", `{"chunk":{"strategy":"fixed","maxRunes":300,"overlap":30},"mode":"hybrid","topK":4,"rerank":"none","candidates":20}`, 403, nil)
	mia.must("POST", "/api/kb/reindex", "", 403, nil)
	root.must("POST", "/api/kb/reindex", "", 200, nil)
}

func TestExperimentsAndPromptDiff(t *testing.T) {
	ts := newTestServer(t, "tok", "")
	code, body := do(t, "GET", ts.URL+"/api/eval/sets", "tok", "")
	if code != 200 || !strings.HasPrefix(body, `[{"name":"default"`) || !strings.Contains(body, `"name":"retrieval"`) {
		t.Fatalf("评测集列表：%d %s", code, body)
	}

	code, body = do(t, "POST", ts.URL+"/api/eval/retrieval", "tok", `{"set":"retrieval","k":3,"configs":[{"mode":"vector","rerank":"none"},{"mode":"hybrid","rerank":"local"}],"note":"对比本地重排"}`)
	if code != 200 {
		t.Fatalf("检索评测：%d %s", code, body)
	}
	var ret struct {
		ID      string `json:"id"`
		Best    string `json:"best"`
		Results []struct {
			Label  string  `json:"label"`
			Recall float64 `json:"recallAtK"`
			MRR    float64 `json:"mrr"`
		} `json:"results"`
	}
	decodeBody(t, body, &ret)
	if ret.ID == "" || len(ret.Results) != 2 || ret.Results[1].Label != "hybrid+local" || ret.Results[1].Recall < 0.8 {
		t.Fatalf("检索评测结果不对：%+v", ret)
	}

	code, body = do(t, "POST", ts.URL+"/api/eval/chunking", "tok", `{"set":"retrieval","k":3,"mode":"hybrid","chunks":[{"strategy":"heading","maxRunes":360,"overlap":60},{"strategy":"fixed","maxRunes":200,"overlap":20}]}`)
	if code != 200 {
		t.Fatalf("切分对比：%d %s", code, body)
	}
	var chunking struct {
		ID      string `json:"id"`
		Results []struct {
			Label  string `json:"label"`
			Chunks int    `json:"chunks"`
		} `json:"results"`
	}
	decodeBody(t, body, &chunking)
	if chunking.ID == "" || len(chunking.Results) != 2 || chunking.Results[0].Chunks == chunking.Results[1].Chunks {
		t.Fatalf("切分对比结果不对：%+v", chunking)
	}

	code, body = do(t, "POST", ts.URL+"/api/eval/run", "tok", `{"versions":["v1","v2"],"note":"v2 加了引用要求"}`)
	if code != 200 {
		t.Fatalf("提示词评测：%d %s", code, body)
	}
	var run struct {
		ID   string `json:"id"`
		Best string `json:"best"`
	}
	decodeBody(t, body, &run)
	if run.ID == "" || run.Best == "" {
		t.Fatalf("提示词评测应保存实验并给出最好的版本：%s", body)
	}

	var list []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		Note string `json:"note"`
	}
	_, body = do(t, "GET", ts.URL+"/api/eval/experiments", "tok", "")
	decodeBody(t, body, &list)
	if len(list) != 3 || list[0].ID != run.ID {
		t.Fatalf("实验记录应有 3 条，最新的在前：%s", body)
	}
	_, body = do(t, "GET", ts.URL+"/api/eval/experiments?kind=retrieval", "tok", "")
	decodeBody(t, body, &list)
	if len(list) != 1 || list[0].Note != "对比本地重排" {
		t.Fatalf("按类型筛选实验记录：%s", body)
	}
	if code, body := do(t, "GET", ts.URL+"/api/eval/experiments/"+ret.ID, "tok", ""); code != 200 || !strings.Contains(body, `"perCase"`) {
		t.Fatalf("实验详情应带逐题结果：%d %s", code, body)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/api/eval/experiments/"+ret.ID, "tok", ""); code != 200 {
		t.Fatalf("删除实验记录：%d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/api/eval/experiments/"+ret.ID, "tok", ""); code != 404 {
		t.Fatalf("删除后应返回 404，得到 %d", code)
	}

	code, body = do(t, "GET", ts.URL+"/api/prompts/assistant/diff?from=v1&to=v2", "tok", "")
	if code != 200 || !strings.Contains(body, `"added"`) || !strings.Contains(body, `"op":"+"`) {
		t.Fatalf("提示词版本对比：%d %s", code, body)
	}
	if code, _ := do(t, "GET", ts.URL+"/api/prompts/assistant/diff?from=v1&to=v99", "tok", ""); code != 404 {
		t.Fatalf("不存在的版本应返回 404，得到 %d", code)
	}
}
