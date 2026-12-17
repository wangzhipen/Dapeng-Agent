package rag

import (
	"context"
	"os"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// 需要 PostgreSQL + pgvector：设置 TEST_DATABASE_URL 后运行（CI 中自动启用）。
func TestPGStore(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 TEST_DATABASE_URL，跳过 pgvector 测试")
	}
	ctx := context.Background()
	store, err := OpenPGStore(ctx, dsn, 256)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	kb, err := NewKB(ctx, store, llm.NewHashEmbedder(256))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(ctx, "", "test/pg.md", "# 测试\n\n## 会议室\n大会议室需要提前一天在 OA 预订，最多占用 2 小时。", nil); err != nil {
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
}
