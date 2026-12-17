package docparse

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func mustParse(t *testing.T, name string, data []byte) Result {
	t.Helper()
	r, err := Parse(context.Background(), name, data)
	if err != nil {
		t.Fatalf("%s：%v", name, err)
	}
	return r
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("缺少 %q，实际内容：\n%s", w, text)
		}
	}
}

func TestTextEncodings(t *testing.T) {
	r := mustParse(t, "a.md", []byte("\xef\xbb\xbf# 标题\r\n\r\n\r\n\r\n正文  \r\n"))
	if r.Text != "# 标题\n\n正文\n" || r.Title != "标题" {
		t.Fatalf("UTF-8 带 BOM：%q %q", r.Text, r.Title)
	}
	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("会议室需要提前预订。"))
	r = mustParse(t, "旧系统导出.txt", gbk)
	contains(t, r.Text, "会议室需要提前预订")
	if _, err := Parse(context.Background(), "a.txt", []byte("\xff\xfea\x00")); err == nil || !strings.Contains(err.Error(), "UTF-16") {
		t.Fatalf("UTF-16 应提示另存：%v", err)
	}
	if _, err := Parse(context.Background(), "a.txt", []byte("  \n\n")); err == nil {
		t.Fatal("空文件应报错")
	}
	if _, err := Parse(context.Background(), "a.exe", []byte("x")); err != ErrUnsupported {
		t.Fatalf("不支持的类型：%v", err)
	}
	if !Supported("制度.DOCX") || Supported("a.doc") {
		t.Fatal("扩展名判断不对")
	}
}

func TestDocxFromLibreOffice(t *testing.T) {
	data, err := os.ReadFile("testdata/policy.docx")
	if err != nil {
		t.Fatal(err)
	}
	r := mustParse(t, "差旅报销制度.docx", data)
	contains(t, r.Text,
		"# 差旅报销制度", "## 住宿标准", "### 报销时限",
		"每晚不超过 600 元",
		"- 酒店发票抬头必须是公司全称",
		"| 职级 | 火车 | 飞机 |", "| P6 及以上 | 一等座 | 经济舱 |",
	)
	if r.Kind != "docx" {
		t.Fatal(r.Kind)
	}
}

// 中文版 Word 的样式 ID 是数字，名字才是 heading N；自定义样式继承标题样式也算标题。
func TestDocxChineseWordStyles(t *testing.T) {
	styles := `<?xml version="1.0"?><w:styles xmlns:w="w">
<w:style w:type="paragraph" w:styleId="1"><w:name w:val="heading 1"/></w:style>
<w:style w:type="paragraph" w:styleId="2"><w:name w:val="heading 2"/></w:style>
<w:style w:type="paragraph" w:styleId="a5"><w:name w:val="我的章节"/><w:basedOn w:val="2"/></w:style>
<w:style w:type="paragraph" w:styleId="a6"><w:name w:val="要点"/><w:pPr><w:outlineLvl w:val="2"/></w:pPr></w:style>
</w:styles>`
	body := `<?xml version="1.0"?><w:document xmlns:w="w"><w:body>
<w:p><w:pPr><w:pStyle w:val="1"/></w:pPr><w:r><w:t>员工手册</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="a5"/></w:pPr><w:r><w:t>考勤</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">上班时间 </w:t></w:r><w:r><w:t>9:00</w:t></w:r><w:r><w:tab/><w:t>弹性 30 分钟</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="a6"/></w:pPr><w:r><w:t>迟到</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/></w:numPr></w:pPr><w:r><w:t>每月 3 次以内不扣款</w:t></w:r></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>假期</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>天数</w:t></w:r></w:p></w:tc></w:tr>
<w:tr><w:tc><w:p><w:r><w:t>年假</w:t></w:r></w:p><w:p><w:r><w:t>满一年</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>5|10</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`
	core := `<?xml version="1.0"?><cp:coreProperties xmlns:cp="c" xmlns:dc="d"><dc:title>员工手册 2026</dc:title></cp:coreProperties>`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, s := range map[string]string{"word/document.xml": body, "word/styles.xml": styles, "docProps/core.xml": core} {
		w, _ := zw.Create(name)
		w.Write([]byte(s))
	}
	zw.Close()
	r := mustParse(t, "手册.docx", buf.Bytes())
	contains(t, r.Text, "# 员工手册\n", "## 考勤\n", "上班时间 9:00\t弹性 30 分钟", "### 迟到\n", "- 每月 3 次以内不扣款", "| 年假<br>满一年 | 5\\|10 |")
	if r.Title != "员工手册 2026" {
		t.Fatalf("标题应来自文档属性：%q", r.Title)
	}
}

func TestDocxBroken(t *testing.T) {
	if _, err := Parse(context.Background(), "a.docx", []byte("PK not really")); err == nil || !strings.Contains(err.Error(), ".doc") {
		t.Fatalf("坏文件应提示：%v", err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	w.Write([]byte("<w:document><w:body><w:p>"))
	zw.Close()
	if _, err := Parse(context.Background(), "a.docx", buf.Bytes()); err == nil {
		t.Fatal("截断的 XML 应报错")
	}
}

func TestPDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("没有 pdftotext")
	}
	data, err := os.ReadFile("testdata/policy.pdf")
	if err != nil {
		t.Fatal(err)
	}
	r := mustParse(t, "差旅报销制度.pdf", data)
	// 排版折行的句子要接回去，否则检索时一句话会被拆到两个块里
	contains(t, r.Text, "差旅报销制度", "超出部分需要部门负责人审批，并在报销单里写明原因", "出差结束后 30 天内提交报销")
	if r.Title != "" {
		t.Fatalf("PDF 没有 Markdown 标题：%q", r.Title)
	}
	if _, err := Parse(context.Background(), "a.pdf", []byte("hello")); err == nil || !strings.Contains(err.Error(), "有效的 PDF") {
		t.Fatalf("不是 PDF：%v", err)
	}
	// 截断的 PDF 要给出明确的错误，不能卡住
	if _, err := Parse(context.Background(), "a.pdf", data[:200]); err == nil {
		t.Fatal("截断的 PDF 应报错")
	}
}

func TestPDFWithoutPdftotext(t *testing.T) {
	old := pdfToText
	pdfToText = "pdftotext-does-not-exist"
	defer func() { pdfToText = old }()
	_, err := Parse(context.Background(), "a.pdf", []byte("%PDF-1.4\n"))
	if err == nil || !strings.Contains(err.Error(), "poppler-utils") {
		t.Fatalf("应提示安装 poppler-utils：%v", err)
	}
}

func TestHTML(t *testing.T) {
	page := `<html><head><title>VPN 使用说明 - 帮助中心</title><style>p{color:red}</style><script>alert(1)</script></head>
<body><nav>首页 | 帮助</nav><h1>VPN 使用说明</h1><p>先安装客户端，&amp; 用工号登录。</p>
<h2>常见问题</h2><ul><li>连不上：检查网络</li><li>掉线：重新登录</li></ul><!-- 注释 --><footer>版权所有</footer></body></html>`
	r := mustParse(t, "vpn.html", []byte(page))
	contains(t, r.Text, "# VPN 使用说明", "先安装客户端，& 用工号登录。", "## 常见问题", "- 连不上：检查网络")
	for _, bad := range []string{"alert", "color:red", "首页", "版权所有", "注释"} {
		if strings.Contains(r.Text, bad) {
			t.Errorf("不该出现 %q：%s", bad, r.Text)
		}
	}
	if r.Title != "VPN 使用说明 - 帮助中心" {
		t.Fatal(r.Title)
	}
}

func TestTooLarge(t *testing.T) {
	if _, err := Parse(context.Background(), "a.txt", make([]byte, MaxSize+1)); err == nil || !strings.Contains(err.Error(), "太大") {
		t.Fatalf("超大文件：%v", err)
	}
}
