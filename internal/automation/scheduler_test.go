package automation

import (
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	// 2026-12-18 是周五
	fri := time.Date(2026, 12, 18, 10, 0, 0, 0, loc)

	s, err := Parse("@weekdays 09:00")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Next(fri); !got.Equal(time.Date(2026, 12, 21, 9, 0, 0, 0, loc)) {
		t.Fatalf("周五 10 点之后的下一个工作日 9 点应是周一：%v", got)
	}
	s, _ = Parse("@daily 18:30")
	if got := s.Next(fri); !got.Equal(time.Date(2026, 12, 18, 18, 30, 0, 0, loc)) {
		t.Fatalf("daily：%v", got)
	}
	s, _ = Parse("@every 15m")
	if got := s.Next(fri); !got.Equal(fri.Add(15 * time.Minute)) {
		t.Fatalf("every：%v", got)
	}
	for _, bad := range []string{"", "@every 10s", "@daily 25:00", "*/5 * * * *", "@weekly 09:00"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("%q 应报错", bad)
		}
	}
}
