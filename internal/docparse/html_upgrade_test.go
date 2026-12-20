package docparse

import (
	"context"
	"strings"
	"testing"
)

func TestHTMLScriptWithStyleStringAndTableToMarkdown(t *testing.T) {
	page := `<html><body>
<script>var s = "</style>"; var secretLeak = "SHOULD_NOT_APPEAR";</script>
<h1>差旅标准</h1>
<table>
  <tr><th>城市</th><th>住宿上限</th></tr>
  <tr><td>北京</td><td>500 元</td></tr>
  <tr><td>成都</td><td>400 元</td></tr>
</table>
</body></html>`
	r, err := Parse(context.Background(), "policy.html", []byte(page))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Text, "SHOULD_NOT_APPEAR") {
		t.Fatalf("script 内含 </style> 不应截断泄漏：%s", r.Text)
	}
	for _, want := range []string{"# 差旅标准", "| 城市 | 住宿上限 |", "| --- | --- |", "| 北京 | 500 元 |"} {
		if !strings.Contains(r.Text, want) {
			t.Fatalf("HTML 表格应转为 Markdown 表格，缺少 %q：\n%s", want, r.Text)
		}
	}
}
