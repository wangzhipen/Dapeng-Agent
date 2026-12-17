package docparse

import (
	"html"
	"regexp"
	"strings"
)

var (
	reDrop    = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head|nav|footer)\b.*?</\s*(script|style|noscript|svg|head|nav|footer)\s*>`)
	reComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reTitle   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHeading = regexp.MustCompile(`(?is)<h([1-6])[^>]*>(.*?)</h[1-6]\s*>`)
	reLi      = regexp.MustCompile(`(?is)<li[^>]*>`)
	reCell    = regexp.MustCompile(`(?is)</t[dh]\s*>`)
	reBlock   = regexp.MustCompile(`(?is)<(br|/p|/div|/tr|/li|/ul|/ol|/table|/section|/article|/blockquote|/pre|hr)\b[^>]*>`)
	reTag     = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpaces  = regexp.MustCompile(`[ \t]+`)
)

// parseHTML 把网页转成带标题的纯文本。导出的帮助中心页面、Confluence 页面都能这样导入。
func parseHTML(s string) (text, title string) {
	if m := reTitle.FindStringSubmatch(s); m != nil {
		title = strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(m[1], "")))
	}
	s = reComment.ReplaceAllString(s, "")
	s = reDrop.ReplaceAllString(s, "")
	s = reHeading.ReplaceAllStringFunc(s, func(h string) string {
		m := reHeading.FindStringSubmatch(h)
		inner := strings.TrimSpace(reSpaces.ReplaceAllString(reTag.ReplaceAllString(m[2], ""), " "))
		return "\n\n" + strings.Repeat("#", int(m[1][0]-'0')) + " " + inner + "\n\n"
	})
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
