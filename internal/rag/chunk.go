// Package rag 实现 RAG 知识库：文档导入、切分、向量化、混合检索（向量 + BM25，RRF 融合）和引用来源。
package rag

import (
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// ChunkOptions 控制切分粒度。
type ChunkOptions struct {
	MaxRunes int // 每块最大字符数
	Overlap  int // 相邻块重叠字符数，避免答案正好被切断
}

// DefaultChunkOptions 是适合中文制度类文档的默认值。
var DefaultChunkOptions = ChunkOptions{MaxRunes: 360, Overlap: 60}

// Piece 是切分出的一段文本，Heading 是它所在的标题路径（如“报销制度 > 差旅标准”）。
type Piece struct {
	Heading string
	Text    string
}

// Split 按 Markdown 标题分节，节内按段落累积到 MaxRunes，超长段落再按句子切开。
// 每块正文前带上标题路径，让检索和模型都知道这段话出自哪里。
func Split(text string, opt ChunkOptions) []Piece {
	if opt.MaxRunes <= 0 {
		opt = DefaultChunkOptions
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	type section struct {
		heading string
		paras   []string
	}
	var sections []section
	var headings []string
	cur := section{}
	var para strings.Builder
	flushPara := func() {
		if p := strings.TrimSpace(para.String()); p != "" {
			cur.paras = append(cur.paras, p)
		}
		para.Reset()
	}
	flushSection := func() {
		flushPara()
		if len(cur.paras) > 0 {
			sections = append(sections, cur)
		}
		cur = section{heading: strings.Join(headings, " > ")}
	}
	for _, line := range strings.Split(text, "\n") {
		trim := strings.TrimSpace(line)
		if level := headingLevel(trim); level > 0 {
			flushSection()
			title := strings.TrimSpace(strings.TrimLeft(trim, "#"))
			if level-1 < len(headings) {
				headings = headings[:level-1]
			}
			for len(headings) < level-1 {
				headings = append(headings, "")
			}
			headings = append(headings, title)
			cur.heading = joinNonEmpty(headings)
			continue
		}
		if trim == "" {
			flushPara()
			continue
		}
		para.WriteString(line)
		para.WriteString("\n")
	}
	flushSection()

	var out []Piece
	for _, sec := range sections {
		var buf []string
		size := 0
		emitted := false
		emit := func() {
			if len(buf) == 0 {
				return
			}
			emitted = true
			out = append(out, Piece{Heading: sec.heading, Text: strings.Join(buf, "\n")})
			// 保留尾部作为下一块的重叠部分
			tail := tailRunes(strings.Join(buf, "\n"), opt.Overlap)
			buf, size = nil, 0
			if tail != "" {
				buf = append(buf, tail)
				size = textutil.RuneLen(tail)
			}
		}
		for _, p := range sec.paras {
			for _, piece := range splitLong(p, opt.MaxRunes) {
				n := textutil.RuneLen(piece)
				if size+n > opt.MaxRunes && size > opt.Overlap {
					emit()
				}
				buf = append(buf, piece)
				size += n
			}
		}
		// 收尾：只剩重叠部分时不再单独成块
		if len(buf) > 0 && (!emitted || size > opt.Overlap) {
			out = append(out, Piece{Heading: sec.heading, Text: strings.Join(buf, "\n")})
		}
	}
	return out
}

func joinNonEmpty(parts []string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, " > ")
}

func headingLevel(line string) int {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(line) || line[n] != ' ' {
		return 0
	}
	return n
}

func splitLong(p string, max int) []string {
	if textutil.RuneLen(p) <= max {
		return []string{p}
	}
	var out []string
	var cur strings.Builder
	n := 0
	for _, r := range p {
		cur.WriteRune(r)
		n++
		end := r == '。' || r == '！' || r == '？' || r == '；' || r == '.' || r == '\n'
		if (end && n >= max/2) || n >= max {
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
			n = 0
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func tailRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return ""
	}
	return string(r[len(r)-n:])
}
