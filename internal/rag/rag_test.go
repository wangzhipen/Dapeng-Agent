package rag

import (
	"context"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

func TestSplitKeepsHeadingsAndSize(t *testing.T) {
	text := "# 制度\n\n## 第一节\n" + strings.Repeat("这是一段很长的说明文字。", 60) + "\n\n## 第二节\n短内容。"
	pieces := Split(text, ChunkOptions{MaxRunes: 200, Overlap: 30})
	if len(pieces) < 3 {
		t.Fatalf("应切成多块，得到 %d 块", len(pieces))
	}
	for _, p := range pieces {
		if n := len([]rune(p.Text)); n > 260 {
			t.Fatalf("块过长：%d", n)
		}
	}
	last := pieces[len(pieces)-1]
	if !strings.Contains(last.Heading, "第二节") || !strings.Contains(last.Text, "短内容") {
		t.Fatalf("最后一块应属于第二节：%+v", last)
	}
}

func newKB(t *testing.T) *KB {
	t.Helper()
	store, err := NewMemoryStore("")
	if err != nil {
		t.Fatal(err)
	}
	kb, err := NewKB(context.Background(), store, llm.NewHashEmbedder(512))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	docs := map[string]string{
		"hr/leave.md":   "# 请假制度\n\n## 年假\n工作满 1 年不满 10 年的，每年 5 天年假。\n\n## 病假\n病假需要提供医院证明。",
		"it/vpn.md":     "# VPN 指南\n\n## 认证失败\nVPN 认证失败时先确认域账号密码没有过期，连续输错 5 次会锁定 30 分钟。",
		"fin/travel.md": "# 差旅制度\n\n## 住宿\n一线城市住宿标准每晚 500 元，其他城市 350 元。",
	}
	for src, text := range docs {
		if _, err := kb.Ingest(ctx, "", src, text, nil); err != nil {
			t.Fatal(err)
		}
	}
	return kb
}

func TestSearchModes(t *testing.T) {
	kb := newKB(t)
	ctx := context.Background()
	for _, mode := range []string{"hybrid", "vector", "keyword"} {
		hits, err := kb.Search(ctx, "VPN 密码输错几次会被锁定", SearchOptions{TopK: 2, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) == 0 || hits[0].Source != "it/vpn.md" {
			t.Fatalf("%s 检索结果不对：%+v", mode, hits)
		}
		if hits[0].N != 1 {
			t.Fatalf("引用编号应从 1 开始：%d", hits[0].N)
		}
	}
}

func TestIngestIsIdempotentAndDeletable(t *testing.T) {
	kb := newKB(t)
	ctx := context.Background()
	before, _ := kb.Documents(ctx)
	if _, err := kb.Ingest(ctx, "", "hr/leave.md", "# 请假制度\n\n## 年假\n工作满 1 年不满 10 年的，每年 5 天年假。\n\n## 病假\n病假需要提供医院证明。", nil); err != nil {
		t.Fatal(err)
	}
	after, _ := kb.Documents(ctx)
	if len(before) != len(after) {
		t.Fatalf("重复导入同一文档不应新增：%d → %d", len(before), len(after))
	}
	if err := kb.Delete(ctx, DocID("hr/leave.md")); err != nil {
		t.Fatal(err)
	}
	hits, _ := kb.Search(ctx, "年假几天", SearchOptions{TopK: 3, Mode: "keyword"})
	for _, h := range hits {
		if h.Source == "hr/leave.md" {
			t.Fatal("删除后不应再检索到")
		}
	}
}
