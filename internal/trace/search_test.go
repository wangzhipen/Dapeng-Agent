package trace

import (
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestSearch(t *testing.T) {
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(store.Of(fs, "trace", "default"), 100)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	recs := []Record{
		{ID: "old", Kind: "chat", Status: "done", Question: "年假怎么算", StartedAt: now.Add(-72 * time.Hour)},
		{ID: "err", Kind: "chat", Status: "error", Question: "VPN 连不上", Error: "timeout", StartedAt: now.Add(-2 * time.Hour)},
		{ID: "rej", Kind: "chat", Status: "rejected", Question: "删除主机", StartedAt: now.Add(-time.Hour)},
		{ID: "wf", Kind: "workflow", Agent: "ops", Status: "done", Question: "巡检", StartedAt: now.Add(-30 * time.Minute),
			Steps: []Step{{Type: "tool", Name: "panel_alerts"}}},
	}
	for _, r := range recs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Feedback("old", -1, "")
	ids := func(f Filter) string {
		var out string
		for _, r := range s.Search(f) {
			out += r.ID + " "
		}
		return out
	}
	cases := []struct {
		f    Filter
		want string
	}{
		{Filter{}, "wf rej err old "},
		{Filter{Kind: "chat"}, "rej err old "},
		{Filter{Status: "failed"}, "rej err "},
		{Filter{Status: "done", Since: now.Add(-24 * time.Hour)}, "wf "},
		{Filter{Keyword: "vpn"}, "err "},
		{Filter{Keyword: "PANEL_alerts"}, "wf "},
		{Filter{Feedback: -1}, "old "},
		{Filter{Limit: 1}, "wf "},
	}
	for _, c := range cases {
		if got := ids(c.f); got != c.want {
			t.Errorf("%+v = %q，期望 %q", c.f, got, c.want)
		}
	}
}
