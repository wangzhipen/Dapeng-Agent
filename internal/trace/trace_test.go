package trace

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStoreMetricsAndFeedback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	s, err := NewStore(path, 100)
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

	// 重新打开文件能恢复记录和反馈
	s2, err := NewStore(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := s2.Get("b"); !ok || r.Feedback != -1 {
		t.Fatalf("反馈没有持久化：%+v", r)
	}
}
