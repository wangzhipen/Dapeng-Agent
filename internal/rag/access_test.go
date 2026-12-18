package rag

import (
	"context"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestAccessAllows(t *testing.T) {
	a := Access{MinRole: "member", Users: []string{"hr@corp.test"}}
	cases := []struct {
		v    Viewer
		ok   bool
		want bool
	}{
		{Viewer{}, false, false},                                    // 定时任务、Webhook：看不到受限文档
		{Viewer{Role: "viewer", Email: "x@corp.test"}, true, false}, // 只读成员
		{Viewer{Role: "viewer", Email: "HR@corp.test"}, true, true}, // 指定人员（邮箱不分大小写）
		{Viewer{Role: "member"}, true, true},
		{Viewer{Role: "viewer", Admin: true}, true, true}, // 平台管理员
	}
	for i, c := range cases {
		if got := a.Allows(c.v, c.ok); got != c.want {
			t.Errorf("case %d: %+v => %v, want %v", i, c.v, got, c.want)
		}
	}
	if !(Access{}).Allows(Viewer{}, false) {
		t.Fatal("没有限制的文档谁都能看")
	}
}

// 可见范围持久化后重新加载、重建索引都还在；删除文档时一并删除。
func TestAccessPersistsAndSurvivesReindex(t *testing.T) {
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
		if err := kb.AttachAccess(ctx, store.Of(fs, "kb_access", "ws")); err != nil {
			t.Fatal(err)
		}
		if err := kb.Attach(ctx, store.Of(fs, "kb_source", "ws"), store.Of(fs, "kb_config", "ws"), nil); err != nil {
			t.Fatal(err)
		}
		return kb
	}
	kb := open()
	doc, err := kb.Ingest(ctx, "薪酬制度", "hr/salary.md", "年度调薪按绩效系数计算，A 档上浮百分之十二。", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(ctx, "请假制度", "hr/leave.md", "年假按工龄计算，满一年五天。", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.SetAccess(ctx, "missing", Access{MinRole: "admin"}); err != ErrDocNotFound {
		t.Fatalf("不存在的文档应报错：%v", err)
	}
	if _, err := kb.SetAccess(ctx, doc.ID, Access{MinRole: "admin"}); err != nil {
		t.Fatal(err)
	}

	hitsFor := func(kb *KB, ctx context.Context) int {
		hits, err := kb.Search(ctx, "绩效系数 调薪", SearchOptions{TopK: 5, MinScore: -1})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, h := range hits {
			if h.Source == "hr/salary.md" {
				n++
			}
		}
		return n
	}
	admin := WithViewer(ctx, Viewer{Role: "admin", Admin: true})
	member := WithViewer(ctx, Viewer{Role: "member"})

	// 重新打开（模拟服务重启）后可见范围还在
	kb = open()
	if _, err := kb.Reindex(admin); err != nil {
		t.Fatal(err)
	}
	if hitsFor(kb, admin) == 0 {
		t.Fatal("管理员应能检索到")
	}
	if hitsFor(kb, member) != 0 || hitsFor(kb, ctx) != 0 {
		t.Fatal("成员和没有身份的调用（定时任务）都不应检索到")
	}
	docs, _ := kb.VisibleDocuments(member)
	if len(docs) != 1 {
		t.Fatalf("成员应只看到 1 篇文档，得到 %d", len(docs))
	}
	// 调参沙箱也按同样的可见范围过滤
	sb, err := kb.Sandbox(member, ChunkOptions{Strategy: "heading", MaxRunes: 200})
	if err != nil {
		t.Fatal(err)
	}
	if hitsFor(sb, member) != 0 || hitsFor(sb, admin) == 0 {
		t.Fatal("沙箱检索也应按可见范围过滤")
	}

	if err := kb.Delete(admin, doc.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(member, "薪酬制度", "hr/salary.md", "新的公开版本。", nil); err != nil {
		t.Fatalf("删除后同名文档应能重新导入且不再受限：%v", err)
	}
	if !kb.CanSee(member, doc.ID) {
		t.Fatal("删除文档时应一并删除可见范围")
	}
}
