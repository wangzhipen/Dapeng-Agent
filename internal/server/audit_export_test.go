package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
)

func TestParseAuditTime(t *testing.T) {
	d, err := parseAuditTime("2026-03-01", true)
	if err != nil || !d.Equal(time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("日期结束 = %v %v", d, err)
	}
	d, err = parseAuditTime("2026-03-01T08:00:00+08:00", false)
	if err != nil || !d.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("RFC3339 = %v %v", d, err)
	}
	if _, err := parseAuditTime("昨天", false); err == nil {
		t.Fatal("非法时间应报错")
	}
}

func TestWriteAuditCSV(t *testing.T) {
	w := httptest.NewRecorder()
	writeAuditCSV(w, []audit.Entry{{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Actor: "张三", Action: "kb.add", Target: "=HYPERLINK(1)", Detail: "a,b", Result: "ok"}})
	body := w.Body.String()
	if !strings.HasPrefix(body, "\xEF\xBB\xBF时间") {
		t.Fatalf("缺少 BOM 或表头：%q", body[:20])
	}
	if !strings.Contains(body, "'=HYPERLINK(1)") || !strings.Contains(body, `"a,b"`) {
		t.Fatalf("内容转义不对：%s", body)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "audit-") {
		t.Fatal("缺少文件名")
	}
}
