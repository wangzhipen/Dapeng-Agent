package rag

import (
	"context"
	"slices"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestNormalizeTopics(t *testing.T) {
	got, err := NormalizeTopics([]string{" Ops ", "ops", "", "运维_1"})
	if err != nil || !slices.Equal(got, []string{"ops", "运维_1"}) {
		t.Fatalf("got %v %v", got, err)
	}
	for _, bad := range [][]string{{"a b"}, {"x/y"}, {"超过二十个字的分类名称超过二十个字的分类名称"}} {
		if _, err := NormalizeTopics(bad); err == nil {
			t.Errorf("%v 应该报错", bad)
		}
	}
}

// 分类 = 目录 + 标签 + 补充的分类；限定范围后只检索范围内的文档；补充的分类持久化，删除文档时一并删除。
func TestTopicsScopeSearch(t *testing.T) {
	ctx := context.Background()
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	open := func() *KB {
		mem, _ := NewMemoryStore("")
		kb, err := NewKB(ctx, mem, llm.NewHashEmbedder(256))
		if err != nil {
			t.Fatal(err)
		}
		if err := kb.AttachTopics(ctx, store.Of(fs, "kb_topics", "ws")); err != nil {
			t.Fatal(err)
		}
		return kb
	}
	kb := open()
	fin, _ := kb.Ingest(ctx, "差旅制度", "finance/travel.md", "出差住宿标准：一线城市每晚 500 元。", nil)
	up, _ := kb.Ingest(ctx, "磁盘处理", "upload/disk.md", "磁盘使用率超过 90% 时先清理日志，住宿无关。", nil)
	tagged, _ := kb.Ingest(ctx, "发布流程", "release.md", "发布前先在预发环境验证。", []string{"OPS"})

	if got := kb.TopicsOf(fin); !slices.Equal(got, []string{"finance"}) {
		t.Fatalf("目录应算分类：%v", got)
	}
	if got := kb.TopicsOf(up); len(got) != 0 {
		t.Fatalf("upload 目录不算分类：%v", got)
	}
	if got := kb.TopicsOf(tagged); !slices.Equal(got, []string{"ops"}) {
		t.Fatalf("导入标签应算分类：%v", got)
	}

	search := func(kb *KB, scope ...string) []string {
		hits, err := kb.Search(WithScope(ctx, scope), "住宿 每晚 多少", SearchOptions{TopK: 5, Mode: "keyword", MinScore: -1})
		if err != nil {
			t.Fatal(err)
		}
		var src []string
		for _, h := range hits {
			src = append(src, h.Source)
		}
		return src
	}
	if got := search(kb); !slices.Contains(got, "finance/travel.md") {
		t.Fatalf("不限范围应能查到差旅制度：%v", got)
	}
	if got := search(kb, "ops"); slices.Contains(got, "finance/travel.md") || slices.Contains(got, "upload/disk.md") {
		t.Fatalf("限定 ops 后不应查到范围外的文档：%v", got)
	}

	if _, err := kb.SetTopics(ctx, up.ID, []string{"Ops", "ops"}); err != nil {
		t.Fatal(err)
	}
	kb2 := open() // 模拟重启
	if _, err := kb2.Ingest(ctx, "磁盘处理", "upload/disk.md", "磁盘使用率超过 90% 时先清理日志，住宿无关。", nil); err != nil {
		t.Fatal(err)
	}
	if got := kb2.ExtraTopics(up.ID); !slices.Equal(got, []string{"ops"}) {
		t.Fatalf("补充的分类应持久化：%v", got)
	}
	if got := search(kb2, "ops"); !slices.Contains(got, "upload/disk.md") {
		t.Fatalf("补充 ops 分类后应能查到：%v", got)
	}
	if err := kb2.Delete(ctx, up.ID); err != nil {
		t.Fatal(err)
	}
	if kb3 := open(); len(kb3.ExtraTopics(up.ID)) != 0 {
		t.Fatal("删除文档后分类应一并删除")
	}
	if _, err := kb.SetTopics(ctx, "nope", []string{"x"}); err != ErrDocNotFound {
		t.Fatalf("不存在的文档应报 ErrDocNotFound：%v", err)
	}
}
