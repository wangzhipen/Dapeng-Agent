package rag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

const policy = "# 差旅制度\n\n## 住宿\n一线城市住宿标准每晚 500 元，其他城市 350 元。超标部分个人承担。\n\n## 补贴\n每天伙食补贴 100 元，不需要发票。\n\n## 发票\n发票抬头必须是公司全称。"

func TestChunkStrategies(t *testing.T) {
	long := strings.Repeat("这是一句话。", 200)
	for _, st := range Strategies {
		o, err := ChunkOptions{Strategy: st, MaxRunes: 120, Overlap: 20}.Normalize()
		if err != nil {
			t.Fatal(err)
		}
		pieces := o.Chunk(policy + "\n\n## 附录\n" + long)
		if len(pieces) < 3 {
			t.Fatalf("%s 应切成多块：%d", st, len(pieces))
		}
		for _, p := range pieces {
			if n := len([]rune(p.Text)); n > 120+20 {
				t.Fatalf("%s 块过长 %d", st, n)
			}
		}
		switch st {
		case StrategyHeading:
			if pieces[0].Heading == "" {
				t.Fatal("heading 策略应带标题路径")
			}
		case StrategySentence, StrategyFixed:
			for _, p := range pieces {
				if p.Heading != "" || strings.Contains(p.Text, "## ") {
					t.Fatalf("%s 策略不应带标题：%+v", st, p)
				}
			}
		}
	}
	bad := []ChunkOptions{{Strategy: "x"}, {MaxRunes: 10}, {MaxRunes: 100, Overlap: 60}, {MaxRunes: 100, Overlap: -1}}
	for _, b := range bad {
		if _, err := b.Normalize(); err == nil {
			t.Fatalf("应校验失败：%+v", b)
		}
	}
}

func attached(t *testing.T) (*KB, store.Store) {
	t.Helper()
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mem, _ := NewMemoryStore("")
	kb, err := NewKB(context.Background(), mem, llm.NewHashEmbedder(256))
	if err != nil {
		t.Fatal(err)
	}
	if err := kb.Attach(context.Background(), store.Of(st, "kb_source", "w"), store.Of(st, "kb_config", "w"), nil); err != nil {
		t.Fatal(err)
	}
	return kb, st
}

func TestConfigReindexAndSandbox(t *testing.T) {
	ctx := context.Background()
	kb, st := attached(t)
	doc, err := kb.Ingest(ctx, "", "fin/travel.md", policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := kb.DocChunks(doc.ID)

	if _, err := kb.SetConfig(ctx, Config{TopK: 99}, "a"); err == nil {
		t.Fatal("TopK 超范围应报错")
	}
	changed, err := kb.SetConfig(ctx, Config{Chunk: ChunkOptions{Strategy: StrategyFixed, MaxRunes: 60, Overlap: 10}, Mode: "keyword", TopK: 2, Rerank: RerankLocal, Candidates: 10}, "admin")
	if err != nil || !changed {
		t.Fatalf("保存配置：%v %v", changed, err)
	}
	res, err := kb.Reindex(ctx)
	if err != nil || len(res.Rebuilt) != 1 || len(res.Missing) != 0 {
		t.Fatalf("重建索引：%+v %v", res, err)
	}
	after, _ := kb.DocChunks(doc.ID)
	if len(after) == len(before) || after[0].Heading != "" {
		t.Fatalf("重建后应按新策略切分：%d → %d", len(before), len(after))
	}
	if d, _ := kb.Doc(doc.ID); !d.CreatedAt.Equal(doc.CreatedAt) {
		t.Fatal("重建索引应保留导入时间")
	}
	// 默认值来自配置：keyword + local 重排 + Top2
	hits, tr, err := kb.SearchDebug(ctx, "上海住宿每晚多少钱", SearchOptions{})
	if err != nil || tr.Mode != "keyword" || tr.Rerank != RerankLocal || len(hits) > 2 || hits[0].Rerank == nil {
		t.Fatalf("应使用保存的配置：%+v %+v %v", tr, hits, err)
	}

	// 配置在重启后保留
	mem2, _ := NewMemoryStore("")
	kb2, _ := NewKB(ctx, mem2, llm.NewHashEmbedder(256))
	if err := kb2.Attach(ctx, store.Of(st, "kb_source", "w"), store.Of(st, "kb_config", "w"), nil); err != nil {
		t.Fatal(err)
	}
	if c := kb2.Config(); c.Mode != "keyword" || c.Chunk.Strategy != StrategyFixed || c.UpdatedBy != "admin" {
		t.Fatalf("配置没有保存：%+v", c)
	}

	// 沙盒用另一种切分，不影响正式索引
	sb, err := kb.Sandbox(ctx, ChunkOptions{Strategy: StrategyHeading, MaxRunes: 200, Overlap: 20})
	if err != nil {
		t.Fatal(err)
	}
	sbChunks, _ := sb.DocChunks(doc.ID)
	now, _ := kb.DocChunks(doc.ID)
	if len(sbChunks) == len(now) || sbChunks[0].Heading == "" {
		t.Fatalf("沙盒应按 heading 切分：%d / %d", len(sbChunks), len(now))
	}

	// 删除文档也删除原文
	if err := kb.Delete(ctx, doc.ID); err != nil {
		t.Fatal(err)
	}
	if srcs, _ := kb.Sources(ctx); len(srcs) != 0 {
		t.Fatal("删除文档后原文应一起删除")
	}
}

func TestReindexReportsDocsWithoutSource(t *testing.T) {
	ctx := context.Background()
	mem, _ := NewMemoryStore("")
	kb, _ := NewKB(ctx, mem, llm.NewHashEmbedder(64))
	if _, err := kb.Ingest(ctx, "", "a.md", policy, nil); err != nil {
		t.Fatal(err)
	}
	st, _ := store.NewFileStore(t.TempDir())
	if err := kb.Attach(ctx, store.Of(st, "s", "w"), nil, nil); err != nil {
		t.Fatal(err)
	}
	res, err := kb.Reindex(ctx)
	if err != nil || len(res.Missing) != 1 || len(res.Rebuilt) != 0 {
		t.Fatalf("没有原文的文档应列为需要重新导入：%+v %v", res, err)
	}
	// 原样再导入一次：内容没变不重新切分，但会补存原文，之后就能重建
	if _, err := kb.Ingest(ctx, "", "a.md", policy, nil); err != nil {
		t.Fatal(err)
	}
	res, err = kb.Reindex(ctx)
	if err != nil || len(res.Missing) != 0 || len(res.Rebuilt) != 1 {
		t.Fatalf("重新导入后应能重建：%+v %v", res, err)
	}
}

func TestSearchTrace(t *testing.T) {
	ctx := context.Background()
	kb := newKB(t)
	hits, tr, err := kb.SearchDebug(ctx, "VPN 输错密码会锁多久", SearchOptions{TopK: 2, Rerank: RerankLocal})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Source != "it/vpn.md" {
		t.Fatalf("应命中 VPN 文档：%+v", hits)
	}
	if len(tr.Tokens) == 0 || len(tr.Stages) < 5 || tr.Reranker != "local" {
		t.Fatalf("检索过程不完整：%+v", tr)
	}
	finals := 0
	for _, c := range tr.Candidates {
		if c.FinalRank > 0 {
			finals++
			if c.Dropped != "" || c.Rerank == nil || c.RerankRank == 0 || c.FusionRank == 0 {
				t.Fatalf("最终结果的各阶段名次不完整：%+v", c)
			}
		} else if c.Dropped == "" {
			t.Fatalf("没进入结果的候选应说明原因：%+v", c)
		}
	}
	if finals != len(hits) {
		t.Fatalf("最终条数不一致：%d / %d", finals, len(hits))
	}
	if !strings.Contains(strings.Join(tr.Candidates[0].Matched, ","), "锁") && len(tr.Candidates[0].Matched) == 0 {
		t.Fatalf("应记录命中的词：%+v", tr.Candidates[0])
	}
	// 最低相关度过滤
	_, tr, _ = kb.SearchDebug(ctx, "VPN 输错密码会锁多久", SearchOptions{TopK: 3, MinScore: 0.99})
	for _, c := range tr.Candidates {
		if c.FinalRank > 0 || !strings.Contains(c.Dropped, "低于最低要求") {
			t.Fatalf("应全部因相关度不足被过滤：%+v", c)
		}
	}
	// 未配置的重排方式：记录错误，退回融合排序，仍然返回结果
	hits, tr, err = kb.SearchDebug(ctx, "年假", SearchOptions{Rerank: RerankAPI})
	if err != nil || len(hits) == 0 || tr.RerankErr == "" {
		t.Fatalf("重排不可用时应退回融合排序：%v %+v", err, tr)
	}
	if _, _, err := kb.SearchDebug(ctx, "年假", SearchOptions{Mode: "bad"}); err == nil {
		t.Fatal("未知检索方式应报错")
	}
}

func TestRerankers(t *testing.T) {
	ctx := context.Background()
	cands := []Candidate{{Title: "VPN", Text: "连续输错 5 次账号会被锁定 30 分钟"}, {Title: "差旅", Text: "住宿标准每晚 500 元"}}
	s, err := LocalReranker{}.Rerank(ctx, "VPN 输错几次会锁定", cands)
	if err != nil || s[0] <= s[1] {
		t.Fatalf("本地重排应把 VPN 排前面：%v %v", s, err)
	}
	s, err = LLMReranker{Model: &llm.Mock{}}.Rerank(ctx, "VPN 输错几次会锁定", cands)
	if err != nil || len(s) != 2 || s[0] <= s[1] {
		t.Fatalf("模型重排：%v %v", s, err)
	}
	for in, want := range map[string][]float64{
		`{"scores":[8, 2]}`:                  {0.8, 0.2},
		"```json\n{\"scores\":[12,-1]}\n```": {1, 0},
		"1: 7\n2: 3":                         {0.7, 0.3},
	} {
		got, err := parseScores(in, 2)
		if err != nil || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("%q → %v %v", in, got, err)
		}
	}
	if _, err := parseScores(`{"scores":[1]}`, 2); err == nil {
		t.Fatal("条数不对应报错")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" || r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"bad key"}`))
			return
		}
		var req struct {
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"index": 1, "relevance_score": 0.1}, {"index": 0, "relevance_score": 0.93}}})
	}))
	defer srv.Close()
	s, err = APIReranker{BaseURL: srv.URL + "/v1/", APIKey: "k", Model: "bge"}.Rerank(ctx, "q", cands)
	if err != nil || s[0] != 0.93 || s[1] != 0.1 {
		t.Fatalf("重排接口：%v %v", s, err)
	}
	if _, err := (APIReranker{BaseURL: srv.URL + "/v1", APIKey: "wrong", Model: "bge"}).Rerank(ctx, "q", cands); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("密钥错误应报错：%v", err)
	}
}

func TestBackfillDir(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := writeFile(dir+"/fin/travel.md", policy); err != nil {
		t.Fatal(err)
	}
	mem, _ := NewMemoryStore("")
	kb, _ := NewKB(ctx, mem, llm.NewHashEmbedder(64))
	if _, err := kb.IngestDir(ctx, dir); err != nil {
		t.Fatal(err)
	}
	st, _ := store.NewFileStore(t.TempDir())
	_ = kb.Attach(ctx, store.Of(st, "s", "w"), nil, nil)
	n, err := kb.BackfillDir(ctx, dir)
	if err != nil || n != 1 {
		t.Fatalf("应补存 1 篇：%d %v", n, err)
	}
	if n, _ := kb.BackfillDir(ctx, dir); n != 0 {
		t.Fatal("已有原文时不应重复补存")
	}
	if res, _ := kb.Reindex(ctx); len(res.Rebuilt) != 1 {
		t.Fatalf("补存后应能重建：%+v", res)
	}
}

func writeFile(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

// 换了向量模型后索引是空的（如 pgvector 换维度用了新表），重建要按保存的原文把文档找回来。
func TestReindexAfterEmbedderChange(t *testing.T) {
	ctx := context.Background()
	st, _ := store.NewFileStore(t.TempDir())
	src, cfg := store.Of(st, "kb_source", "w"), store.Of(st, "kb_config", "w")
	old, _ := NewMemoryStore("")
	kb, _ := NewKB(ctx, old, llm.NewHashEmbedder(64))
	if err := kb.Attach(ctx, src, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(ctx, "", "a.md", policy, nil); err != nil {
		t.Fatal(err)
	}

	fresh, _ := NewMemoryStore("")
	kb2, _ := NewKB(ctx, fresh, llm.NewHashEmbedder(128))
	if err := kb2.Attach(ctx, src, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if docs, _ := kb2.Documents(ctx); len(docs) != 0 {
		t.Fatalf("新索引应为空：%d", len(docs))
	}
	res, err := kb2.Reindex(ctx)
	if err != nil || len(res.Rebuilt) != 1 || len(res.Missing) != 0 {
		t.Fatalf("应按原文重建：%+v %v", res, err)
	}
	if hits, _ := kb2.Search(ctx, "出差住宿", SearchOptions{TopK: 1}); len(hits) == 0 || hits[0].Source != "a.md" {
		t.Fatalf("重建后检索：%+v", hits)
	}
	if n, _ := kb2.DocsWithoutSource(ctx); n != 0 {
		t.Fatalf("没有缺原文的文档，得到 %d", n)
	}
}
