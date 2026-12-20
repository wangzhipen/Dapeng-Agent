package docparse

import (
	"html"
	"regexp"
	"strings"
)

var (
	// 按标签名逐个剔除，避免 RE2 无反向引用导致 <script> 里含 "</style>" 时截断泄漏。
	reDropTags = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<script\b[^>]*>.*?</\s*script\s*>`),
		regexp.MustCompile(`(?is)<style\b[^>]*>.*?</\s*style\s*>`),
		regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</\s*noscript\s*>`),
		regexp.MustCompile(`(?is)<svg\b[^>]*>.*?</\s*svg\s*>`),
		regexp.MustCompile(`(?is)<head\b[^>]*>.*?</\s*head\s*>`),
		regexp.MustCompile(`(?is)<nav\b[^>]*>.*?</\s*nav\s*>`),
		regexp.MustCompile(`(?is)<footer\b[^>]*>.*?</\s*footer\s*>`),
	}
	reComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reTitle    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reTable    = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</\s*table\s*>`)
	reTableRow = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</\s*tr\s*>`)
	reTableCol = regexp.MustCompile(`(?is)<t[dh]\b[^>]*>(.*?)</\s*t[dh]\s*>`)
	reHeadings = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<h1\b[^>]*>(.*?)</\s*h1\s*>`),
		regexp.MustCompile(`(?is)<h2\b[^>]*>(.*?)</\s*h2\s*>`),
		regexp.MustCompile(`(?is)<h3\b[^>]*>(.*?)</\s*h3\s*>`),
		regexp.MustCompile(`(?is)<h4\b[^>]*>(.*?)</\s*h4\s*>`),
		regexp.MustCompile(`(?is)<h5\b[^>]*>(.*?)</\s*h5\s*>`),
		regexp.MustCompile(`(?is)<h6\b[^>]*>(.*?)</\s*h6\s*>`),
	}
	reLi     = regexp.MustCompile(`(?is)<li[^>]*>`)
	reBr     = regexp.MustCompile(`(?is)<br\s*/?>`)
	reCell   = regexp.MustCompile(`(?is)</t[dh]\s*>`)
	reBlock  = regexp.MustCompile(`(?is)<(br|/p|/div|/tr|/li|/ul|/ol|/table|/section|/article|/blockquote|/pre|hr)\b[^>]*>`)
	reTag    = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpaces = regexp.MustCompile(`[ \t]+`)
)

// parseHTML 把网页转成带标题和表格的 Markdown 文本。导出的帮助中心页面、Confluence 页面都能这样导入。
func parseHTML(s string) (text, title string) {
	if m := reTitle.FindStringSubmatch(s); m != nil {
		title = strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(m[1], "")))
	}
	s = reComment.ReplaceAllString(s, "")
	for _, re := range reDropTags {
		s = re.ReplaceAllString(s, "")
	}
	s = reTable.ReplaceAllStringFunc(s, func(tbl string) string {
		m := reTable.FindStringSubmatch(tbl)
		if m == nil {
			return tbl
		}
		var rows [][]string
		for _, rm := range reTableRow.FindAllStringSubmatch(m[1], -1) {
			var cells []string
			for _, cm := range reTableCol.FindAllStringSubmatch(rm[1], -1) {
				cell := reBr.ReplaceAllString(cm[1], "\n")
				cell = reTag.ReplaceAllString(cell, "")
				cell = html.UnescapeString(cell)
				var parts []string
				for _, line := range strings.Split(cell, "\n") {
					if t := strings.TrimSpace(reSpaces.ReplaceAllString(line, " ")); t != "" {
						parts = append(parts, strings.ReplaceAll(t, "|", `\|`))
					}
				}
				cells = append(cells, strings.Join(parts, "<br>"))
			}
			if len(cells) > 0 {
				rows = append(rows, cells)
			}
		}
		if len(rows) == 0 {
			return "\n"
		}
		return "\n" + markdownTable(rows) + "\n"
	})
	for lvl, re := range reHeadings {
		prefix := strings.Repeat("#", lvl+1) + " "
		s = re.ReplaceAllStringFunc(s, func(h string) string {
			m := re.FindStringSubmatch(h)
			inner := strings.TrimSpace(reSpaces.ReplaceAllString(reTag.ReplaceAllString(m[1], ""), " "))
			return "\n\n" + prefix + inner + "\n\n"
		})
	}
	s = reLi.ReplaceAllString(s, "\n- ")
	s = reCell.ReplaceAllString(s, " \t")
	s = reBlock.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
	}
	return strings.Join(lines, "\n"), title
}
