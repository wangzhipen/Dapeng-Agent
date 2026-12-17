// Package docparse 把客户上传的文件转换成知识库能切分的 Markdown 文本。
//
// 支持 .md / .markdown / .txt（UTF-8 或 GBK/GB18030）、.docx（Word）、.pdf（需要
// poppler-utils 里的 pdftotext，Docker 镜像已自带）、.html / .htm。
// Word 和 HTML 的标题会转成 Markdown 标题，表格转成 Markdown 表格，这样切分时能按章节走。
package docparse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// MaxSize 是单个文件允许的最大字节数。
const MaxSize = 20 << 20

// Exts 是支持的扩展名（小写，带点），前端和错误提示都用它。
var Exts = []string{".md", ".markdown", ".txt", ".docx", ".pdf", ".html", ".htm"}

// ErrUnsupported 表示扩展名不在支持列表里。
var ErrUnsupported = errors.New("目前支持 .md / .txt / .docx / .pdf / .html 文件")

// Result 是解析结果。
type Result struct {
	Text  string // Markdown 文本
	Title string // 从文件里读到的标题（Word 的文档标题或第一个一级标题），可能为空
	Kind  string // markdown / text / docx / pdf / html
}

// Supported 判断文件名是否是支持的类型。
func Supported(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	for _, e := range Exts {
		if e == ext {
			return true
		}
	}
	return false
}

// Parse 按扩展名解析文件内容。
func Parse(ctx context.Context, name string, data []byte) (Result, error) {
	if len(data) > MaxSize {
		return Result{}, fmt.Errorf("文件太大（%d MB），单个文件不能超过 %d MB", len(data)>>20, MaxSize>>20)
	}
	var (
		r   Result
		err error
	)
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown":
		r.Kind = "markdown"
		r.Text, err = decodeText(data)
	case ".txt":
		r.Kind = "text"
		r.Text, err = decodeText(data)
	case ".docx":
		r.Kind = "docx"
		r.Text, r.Title, err = parseDocx(data)
	case ".pdf":
		r.Kind = "pdf"
		r.Text, err = parsePDF(ctx, data)
	case ".html", ".htm":
		r.Kind = "html"
		var s string
		if s, err = decodeText(data); err == nil {
			r.Text, r.Title = parseHTML(s)
		}
	default:
		return Result{}, ErrUnsupported
	}
	if err != nil {
		return Result{}, err
	}
	r.Text = tidy(r.Text)
	if strings.TrimSpace(r.Text) == "" {
		if r.Kind == "pdf" {
			return Result{}, errors.New("这个 PDF 里没有可以提取的文字（可能是扫描件或图片），请先做文字识别（OCR）再上传")
		}
		return Result{}, errors.New("文件里没有文字内容")
	}
	if r.Title == "" {
		r.Title = firstHeading(r.Text)
	}
	return r, nil
}

// decodeText 识别 UTF-8（含 BOM）和 GBK/GB18030 两种常见编码。
func decodeText(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if utf8.Valid(data) {
		return string(data), nil
	}
	if bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")) {
		return "", errors.New("暂不支持 UTF-16 编码的文本，请另存为 UTF-8 后再上传")
	}
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	if err != nil || !utf8.Valid(out) {
		return "", errors.New("无法识别文件编码，请另存为 UTF-8 后再上传")
	}
	return string(out), nil
}

// tidy 统一换行，去掉行尾空白和多余空行。
func tidy(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = strings.ReplaceAll(s, "\f", "\n")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}

func firstHeading(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if t, ok := strings.CutPrefix(l, "# "); ok {
			return strings.TrimSpace(t)
		}
	}
	return ""
}
