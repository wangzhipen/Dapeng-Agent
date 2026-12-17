package docparse

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const maxDocxXML = 64 << 20 // 解压后 document.xml 的上限，防止压缩炸弹

// parseDocx 读取 Word（.docx）文件：标题样式转成 Markdown 标题，列表转成 "- "，表格转成 Markdown 表格。
func parseDocx(data []byte) (text, title string, err error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", "", errors.New("这不是有效的 Word（.docx）文件；旧版 .doc 请先在 Word 里另存为 .docx")
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	doc := files["word/document.xml"]
	if doc == nil {
		return "", "", errors.New("Word 文件里找不到正文（word/document.xml）")
	}
	levels := map[string]int{}
	if f := files["word/styles.xml"]; f != nil {
		if b, err := readZip(f); err == nil {
			levels = styleLevels(b)
		}
	}
	if f := files["docProps/core.xml"]; f != nil {
		if b, err := readZip(f); err == nil {
			title = coreTitle(b)
		}
	}
	b, err := readZip(doc)
	if err != nil {
		return "", "", err
	}
	text, err = docxBody(b, levels)
	return text, title, err
}

func readZip(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > maxDocxXML {
		return nil, errors.New("Word 文件内容太大")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxDocxXML+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxDocxXML {
		return nil, errors.New("Word 文件内容太大")
	}
	return b, nil
}

var headingName = regexp.MustCompile(`(?i)^(heading|标题)\s*([1-9])$`)

// styleLevels 从 styles.xml 里找出每个段落样式对应的标题级别。
// 中文版 Word 的样式 ID 常是 "1"、"2"，名字才是 "heading 1"，所以按名字和大纲级别判断。
func styleLevels(b []byte) map[string]int {
	type style struct {
		Type    string `xml:"type,attr"`
		ID      string `xml:"styleId,attr"`
		Name    val    `xml:"name"`
		BasedOn val    `xml:"basedOn"`
		PPr     struct {
			Outline *val `xml:"outlineLvl"`
		} `xml:"pPr"`
	}
	var s struct {
		Styles []style `xml:"style"`
	}
	if xml.Unmarshal(b, &s) != nil {
		return map[string]int{}
	}
	out := map[string]int{}
	based := map[string]string{}
	for _, st := range s.Styles {
		if st.Type != "paragraph" {
			continue
		}
		based[st.ID] = st.BasedOn.Val
		if m := headingName.FindStringSubmatch(strings.TrimSpace(st.Name.Val)); m != nil {
			out[st.ID], _ = strconv.Atoi(m[2])
		} else if strings.EqualFold(st.Name.Val, "title") {
			out[st.ID] = 1
		} else if st.PPr.Outline != nil {
			if n, err := strconv.Atoi(st.PPr.Outline.Val); err == nil && n < 9 {
				out[st.ID] = n + 1
			}
		}
	}
	// 继承自标题样式的自定义样式也算标题
	for id := range based {
		if _, ok := out[id]; ok {
			continue
		}
		for p, n := based[id], 0; p != "" && n < 10; p, n = based[p], n+1 {
			if l, ok := out[p]; ok {
				out[id] = l
				break
			}
		}
	}
	return out
}

type val struct {
	Val string `xml:"val,attr"`
}

func coreTitle(b []byte) string {
	var c struct {
		Title string `xml:"title"`
	}
	if xml.Unmarshal(b, &c) != nil {
		return ""
	}
	return strings.TrimSpace(c.Title)
}

// docxBody 流式读取正文。只关心段落、文字、换行、制表符和表格，其余标记忽略。
func docxBody(b []byte, levels map[string]int) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var (
		out      strings.Builder
		para     strings.Builder
		style    string
		list     bool
		inText   bool
		depth    int // 表格嵌套深度
		rows     [][]string
		row      []string
		cell     strings.Builder
		cellUsed bool
	)
	flushPara := func() {
		t := strings.TrimSpace(para.String())
		para.Reset()
		lvl, isHeading := levels[style]
		l := list
		style, list = "", false
		if depth > 0 {
			if t != "" {
				if cellUsed {
					cell.WriteString("<br>")
				}
				cell.WriteString(t)
				cellUsed = true
			}
			return
		}
		if t == "" {
			out.WriteString("\n")
			return
		}
		switch {
		case isHeading && lvl > 0:
			out.WriteString(strings.Repeat("#", min(lvl, 6)) + " " + t + "\n\n")
		case l:
			out.WriteString("- " + t + "\n")
		default:
			out.WriteString(t + "\n\n")
		}
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errors.New("Word 文件正文格式有误，无法解析")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				if depth == 0 {
					rows = nil
				}
				depth++
			case "tr":
				if depth == 1 {
					row = nil
				}
			case "tc":
				if depth == 1 {
					cell.Reset()
					cellUsed = false
				}
			case "pStyle":
				style = attr(t, "val")
			case "numPr":
				list = true
			case "t":
				inText = true
			case "tab":
				para.WriteString("\t")
			case "br", "cr":
				para.WriteString("\n")
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				flushPara()
			case "tc":
				if depth == 1 {
					row = append(row, strings.ReplaceAll(cell.String(), "|", "\\|"))
				}
			case "tr":
				if depth == 1 {
					rows = append(rows, row)
				}
			case "tbl":
				depth--
				if depth == 0 {
					out.WriteString(markdownTable(rows))
				}
			}
		case xml.CharData:
			if inText {
				para.Write(t)
			}
		}
	}
	return out.String(), nil
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func markdownTable(rows [][]string) string {
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	if width == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n")
	for i, r := range rows {
		for len(r) < width {
			r = append(r, "")
		}
		b.WriteString("| " + strings.Join(r, " | ") + " |\n")
		if i == 0 {
			b.WriteString("|" + strings.Repeat(" --- |", width) + "\n")
		}
	}
	b.WriteString("\n")
	return b.String()
}
