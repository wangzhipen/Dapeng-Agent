package rag

import (
	"context"
	"os"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 需要 PostgreSQL + pgvector：设置 TEST_DATABASE_URL 后运行（CI 中自动启用）。
func TestPGStore(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 TEST_DATABASE_URL，跳过 pgvector 测试")
	}
	ctx := context.Background()
	pg, err := OpenPGStore(ctx, dsn, 256)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() }) // 先登记，最后执行：要在删除测试文档之后再关连接
	kb, err := NewKB(ctx, pg, llm.NewHashEmbedder(256))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := kb.Attach(ctx, store.Of(meta, "kb_source", "t"), store.Of(meta, "kb_config", "t"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(ctx, "", "test/pg.md", "# 测试\n\n## 会议室\n大会议室需要提前一天在 OA 预订，最多占用 2 小时。\n\n## 投影仪\n投影仪在前台登记借用，用完当天归还。", nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kb.Delete(ctx, DocID("test/pg.md")) })
	for _, mode := range []string{"vector", "hybrid"} {
		hits, err := kb.Search(ctx, "会议室怎么预订", SearchOptions{TopK: 1, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) == 0 || hits[0].Source != "test/pg.md" {
			t.Fatalf("%s：%+v", mode, hits)
		}
	}

	// 换成固定长度切分后重建：pgvector 里的旧块被替换，检索照常
	before, _ := kb.DocChunks(DocID("test/pg.md"))
	if _, err := kb.SetConfig(ctx, Config{Chunk: ChunkOptions{Strategy: StrategyFixed, MaxRunes: 50, Overlap: 0}, Mode: "hybrid", TopK: 3, Rerank: RerankNone, Candidates: 20}, "t"); err != nil {
		t.Fatal(err)
	}
	res, err := kb.Reindex(ctx)
	if err != nil || len(res.Rebuilt) != 1 {
		t.Fatalf("重建：%+v %v", res, err)
	}
	after, _ := kb.DocChunks(DocID("test/pg.md"))
	if len(before) == 0 || before[0].Heading == "" || len(after) == 0 || after[0].Heading != "" {
		t.Fatalf("重建后应按固定长度切分：之前 %d 块，之后 %+v", len(before), after)
	}
	hits, _, err := kb.SearchDebug(ctx, "投影仪找谁借", SearchOptions{})
	if err != nil || len(hits) == 0 || hits[0].Source != "test/pg.md" {
		t.Fatalf("重建后检索：%+v %v", hits, err)
	}
}
