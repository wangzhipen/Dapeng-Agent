package docparse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// pdfToText 是 pdftotext 的路径，测试里可以替换。
var pdfToText = "pdftotext"

// parsePDF 调用 poppler 的 pdftotext 提取文字。它对中文字体（ToUnicode 映射）的支持比纯 Go 实现可靠得多。
func parsePDF(ctx context.Context, data []byte) (string, error) {
	if !bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("%PDF-")) {
		return "", errors.New("这不是有效的 PDF 文件")
	}
	bin, err := exec.LookPath(pdfToText)
	if err != nil {
		return "", errors.New("服务器上没有安装 pdftotext，暂时不能解析 PDF：Docker 镜像已自带；直接运行二进制时请安装 poppler-utils（apt install poppler-utils）")
	}
	f, err := os.CreateTemp("", "dapeng-*.pdf")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	f.Close()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "-enc", "UTF-8", "-eol", "unix", "-q", f.Name(), "-")
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case ctx.Err() != nil:
			return "", errors.New("PDF 解析超时（超过 2 分钟），请拆分后再上传")
		case strings.Contains(strings.ToLower(msg), "password") || strings.Contains(msg, "Incorrect password"):
			return "", errors.New("这个 PDF 设置了密码，请去掉密码后再上传")
		case msg != "":
			return "", fmt.Errorf("PDF 解析失败：%s", msg)
		}
		return "", fmt.Errorf("PDF 解析失败：%v", err)
	}
	return joinPDFLines(out.String()), nil
}

// joinPDFLines 把 PDF 里因为排版折行的句子接回去：中文行尾没有标点时直接接上，
// 英文行尾接一个空格；空行和明显的列表、标题行保持原样。
func joinPDFLines(s string) string {
	pages := strings.Split(s, "\f")
	var b strings.Builder
	for _, page := range pages {
		lines := strings.Split(page, "\n")
		for i := 0; i < len(lines); i++ {
			l := strings.TrimSpace(lines[i])
			b.WriteString(l)
			if l == "" || i == len(lines)-1 {
				b.WriteString("\n")
				continue
			}
			next := strings.TrimSpace(lines[i+1])
			if next == "" || endsSentence(l) || startsBlock(next) || runeLen(l) < 18 {
				b.WriteString("\n")
				continue
			}
			if isASCIIWord(lastRune(l)) && isASCIIWord(firstRune(next)) {
				b.WriteString(" ")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func endsSentence(s string) bool {
	return strings.ContainsRune("。！？；：.!?;:）)」』\"”", lastRune(s))
}

func startsBlock(s string) bool {
	r := firstRune(s)
	if strings.ContainsRune("-•·●○■□◆*（(【[第一二三四五六七八九十", r) {
		return true
	}
	return r >= '0' && r <= '9'
}

func isASCIIWord(r rune) bool {
	return r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ',' || r == '-')
}

func runeLen(s string) int { return len([]rune(s)) }

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	r := []rune(s)
	if len(r) == 0 {
		return 0
	}
	return r[len(r)-1]
}
