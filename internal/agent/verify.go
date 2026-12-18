package agent

import (
	"regexp"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
)

var (
	reNumber   = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	reCiteMark = regexp.MustCompile(`\[\d{1,2}\]`)
	reListNum  = regexp.MustCompile(`(?m)^\s*(?:[-*]\s*)?\d{1,2}[.、)）]\s`)
)

// numbersIn 取出文本里的数字，去掉千分位逗号，小数末尾的 0 去掉（1.50 → 1.5）。
func numbersIn(s string) []string {
	var out []string
	for _, m := range reNumber.FindAllString(s, -1) {
		n := strings.ReplaceAll(m, ",", "")
		if strings.Contains(n, ".") {
			n = strings.TrimRight(strings.TrimRight(n, "0"), ".")
		}
		out = append(out, n)
	}
	return out
}

// UnverifiedNumbers 找出回答里在引用、工具结果和对话中都没出现过的数字。
// 只是提示「请核对」，不改回答：模型做了合理的推算（例如 3 晚 × 500 元 = 1500 元）也会被列出来，这正是需要人看一眼的地方。
// 引用编号 [n]、列表序号不算。
func UnverifiedNumbers(answer string, msgs []llm.Message, cites []rag.Hit) []string {
	body := reCiteMark.ReplaceAllString(answer, " ")
	body = reListNum.ReplaceAllString(body, " ")
	nums := numbersIn(body)
	if len(nums) == 0 {
		return nil
	}
	known := map[string]bool{}
	add := func(s string) {
		for _, n := range numbersIn(s) {
			known[n] = true
		}
	}
	for i, m := range msgs {
		if i == len(msgs)-1 && m.Role == "assistant" && m.Content == answer {
			continue // 回答本身
		}
		add(m.Content)
		for _, c := range m.ToolCalls {
			add(c.Arguments)
		}
	}
	for _, h := range cites {
		add(h.Title + " " + h.Heading + " " + h.Text)
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range nums {
		if known[n] || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}
