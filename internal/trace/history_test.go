package trace

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 内存里只放最近 5 条：更早的记录要从存储里查，统计、检索、详情都不受内存条数限制。
func TestHistoryBeyondMemory(t *testing.T) {
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(store.Of(fs, "trace", "ws"), 5)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 20; i++ {
		r := Record{ID: fmt.Sprintf("r%02d", i), Kind: "chat", Agent: "helpdesk", Question: fmt.Sprintf("问题 %d", i), Status: "done", DurationMS: 100, StartedAt: now.Add(-time.Duration(20-i) * time.Hour)}
		if i == 2 {
			r.Status, r.Question, r.Feedback = "error", "VPN 连不上", -1
		}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if m := s.Summary(now.Add(-48 * time.Hour)); m.Runs != 5 {
		t.Fatalf("内存里只有 5 条：%d", m.Runs)
	}
	m := s.SummaryCtx(ctx, now.Add(-48*time.Hour))
	if m.Runs != 20 || m.Finished != 20 || m.Feedback != 1 || m.Truncated {
		t.Fatalf("应统计全部 20 条：%+v", m)
	}
	if m := s.SummaryCtx(ctx, now.Add(-3*time.Hour-time.Minute)); m.Runs != 3 {
		t.Fatalf("最近 3 小时在内存里：%+v", m)
	}

	got := s.SearchCtx(ctx, Filter{Since: now.Add(-48 * time.Hour), Status: "failed", Limit: 50})
	if len(got) != 1 || got[0].ID != "r02" {
		t.Fatalf("应从存储里查到较早的失败记录：%+v", got)
	}
	got = s.SearchCtx(ctx, Filter{Since: now.Add(-48 * time.Hour), Keyword: "vpn", Feedback: -1, Limit: 50})
	if len(got) != 1 || got[0].ID != "r02" {
		t.Fatalf("关键字和反馈：%+v", got)
	}
	got = s.SearchCtx(ctx, Filter{Since: now.Add(-48 * time.Hour), Limit: 7})
	if len(got) != 7 || got[0].ID != "r19" || got[6].ID != "r13" {
		t.Fatalf("应按时间倒序取 7 条：%v", ids(got))
	}
	if _, ok := s.Get("r01"); ok {
		t.Fatal("r01 不应在内存里")
	}
	if r, ok := s.GetCtx(ctx, "r01"); !ok || r.Question != "问题 1" {
		t.Fatalf("应能从存储里读到较早的详情：%+v", r)
	}
}

func ids(rs []Record) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}
