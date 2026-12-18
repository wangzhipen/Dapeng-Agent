package agent

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

var (
	reNumber = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	// reCalc 匹配回答里写出来的算式，例如「500 × 3 = 1500」「1500 + 800 = 2300」
	reCalc     = regexp.MustCompile(`((?:\(?\s*\d+(?:[.,]\d+)*\s*\)?\s*[+\-−×xX*/÷]\s*)+\(?\s*\d+(?:[.,]\d+)*\s*\)?)\s*[=＝]\s*(\d+(?:[.,]\d+)*)`)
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
	// 回答里写出来的算式：左边的数都有出处、并且算对了，结果也算有出处；算错的结果照样提示核对
	for _, m := range reCalc.FindAllStringSubmatch(body, -1) {
		lhs, rhs := m[1], numbersIn(m[2])
		ok := len(rhs) == 1
		for _, n := range numbersIn(lhs) {
			ok = ok && known[n]
		}
		if !ok {
			continue
		}
		expr := strings.NewReplacer("×", "*", "x", "*", "X", "*", "÷", "/", "−", "-", ",", "").Replace(lhs)
		if v, err := tools.Eval(expr); err == nil {
			if want, err := strconv.ParseFloat(rhs[0], 64); err == nil && math.Abs(v-want) < 0.01 {
				known[rhs[0]] = true
			}
		}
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
