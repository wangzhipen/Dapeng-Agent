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
	for _, bad := range []string{"", "@every 10s", "@daily 25:00", "*/5 * * *", "@weekly 09:00"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("%q 应报错", bad)
		}
	}
}

func TestCron(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct{ spec, after, want string }{
		{"0 9 * * 1-5", "2026-12-18 09:00", "2026-12-21 09:00"}, // 周五 9 点之后 → 下周一
		{"*/15 8-18 * * *", "2026-12-18 18:50", "2026-12-19 08:00"},
		{"*/15 8-18 * * *", "2026-12-18 10:01", "2026-12-18 10:15"},
		{"30 2 1 * *", "2026-12-18 00:00", "2027-01-01 02:30"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"0 12 * * 0", "2026-12-18 00:00", "2026-12-20 12:00"}, // 周日
		{"0 12 * * 7", "2026-12-18 00:00", "2026-12-20 12:00"}, // 7 也是周日
		{"0 8 1 * 1", "2026-12-18 00:00", "2026-12-21 08:00"},  // 日和星期都限定：满足其一
		{"5/20 * * * *", "2026-12-18 10:06", "2026-12-18 10:25"},
		{"0,30 9 * * *", "2026-12-18 09:10", "2026-12-18 09:30"},
		{"@hourly", "2026-12-18 09:10", "2026-12-18 10:00"},
	}
	for _, c := range cases {
		s, err := Parse(c.spec)
		if err != nil {
			t.Fatalf("%s：%v", c.spec, err)
		}
		if got := s.Next(at(c.after)); !got.Equal(at(c.want)) {
			t.Errorf("%s 在 %s 之后应是 %s，实际 %s", c.spec, c.after, c.want, got.Format("2006-01-02 15:04"))
		}
	}
	for _, bad := range []string{"60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "a * * * *", "0 0 30 2 *", "* * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q 应报错", bad)
		}
	}
}
