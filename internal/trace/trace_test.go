package trace

import (
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestStoreMetricsAndFeedback(t *testing.T) {
	dir := t.TempDir()
	fs, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	col := store.Of(fs, "trace", "default")
	s, err := NewStore(col, 100)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i, d := range []int64{100, 200, 300, 400, 1000} {
		st := "done"
		if i == 4 {
			st = "error"
		}
		r := Record{ID: string(rune('a' + i)), Kind: "chat", Agent: "helpdesk", Status: st, DurationMS: d, Tokens: 100, StartedAt: now,
			Steps: []Step{{Type: "tool", Name: "knowledge_search", DurationMS: 10}}}
		if i < 2 {
			r.Citations = 1
		}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Feedback("a", 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Feedback("b", -1, "不准确"); err != nil {
		t.Fatal(err)
	}
	m := s.Summary(now.Add(-time.Hour))
	if m.Runs != 5 || m.SuccessRate != 0.8 || m.TotalTokens != 500 || m.Feedback != 2 || m.Positive != 0.5 {
		t.Fatalf("指标不对：%+v", m)
	}
	if m.P95LatencyMS != 1000 {
		t.Fatalf("p95 = %d", m.P95LatencyMS)
	}

	// 等用户确认的运行不算失败，也不进成功率的分母
	if err := s.Save(Record{ID: "f", Kind: "chat", Agent: "helpdesk", Status: "waiting_confirm", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if m := s.Summary(now.Add(-time.Hour)); m.Runs != 6 || m.Finished != 5 || m.Pending != 1 || m.SuccessRate != 0.8 {
		t.Fatalf("等确认的运行影响了成功率：%+v", m)
	}

	// 重新打开文件能恢复记录和反馈
	fs2, _ := store.NewFileStore(dir) // 新实例，不共享内存缓存
	s2, err := NewStore(store.Of(fs2, "trace", "default"), 100)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := s2.Get("b"); !ok || r.Feedback != -1 {
		t.Fatalf("反馈没有持久化：%+v", r)
	}
}
