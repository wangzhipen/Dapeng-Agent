// Package eval 是智能体的评测与调优工具：用一组带标准答案的问题（评测集）跑智能体，
// 计算工具选择准确率、检索召回率、关键词命中、引用率、拒答正确率、延迟和 token，
// 并可以在多个提示词版本、多种检索策略之间做对比，用数据决定“改了提示词到底有没有变好”。
package eval

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
)

// Case 是一条评测用例。
type Case struct {
	ID       string `yaml:"id" json:"id"`
	Agent    string `yaml:"agent" json:"agent"`
	Question string `yaml:"question" json:"question"`
	Expect   Expect `yaml:"expect" json:"expect"`
}

// Expect 是期望结果，未填写的项不参与评分。
type Expect struct {
	Tool     string   `yaml:"tool" json:"tool,omitempty"`         // 必须调用的工具
	Keywords []string `yaml:"keywords" json:"keywords,omitempty"` // 回答中应出现的关键词
	Sources  []string `yaml:"sources" json:"sources,omitempty"`   // 检索结果应命中的文档来源
	Citation bool     `yaml:"citation" json:"citation,omitempty"` // 回答必须带 [n] 引用
	Refuse   bool     `yaml:"refuse" json:"refuse,omitempty"`     // 应该拒答（知识库没有相关资料）
}

// LoadCases 读取评测集 YAML。
func LoadCases(path string) ([]Case, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []Case
	if err := yaml.Unmarshal(data, &cases); err != nil {
		return nil, err
	}
	for i, c := range cases {
		if c.ID == "" || c.Question == "" {
			return nil, fmt.Errorf("第 %d 条用例缺少 id 或 question", i+1)
		}
	}
	return cases, nil
}

// CaseResult 是单条用例的结果。
type CaseResult struct {
	ID         string             `json:"id"`
	Question   string             `json:"question"`
	Answer     string             `json:"answer"`
	Tools      []string           `json:"tools"`
	Sources    []string           `json:"sources"`
	Checks     map[string]float64 `json:"checks"` // 每项 0~1
	Score      float64            `json:"score"`
	Pass       bool               `json:"pass"`
	Error      string             `json:"error,omitempty"`
	Tokens     int                `json:"tokens"`
	DurationMS int64              `json:"durationMs"`
}

// Summary 是一次评测的汇总。
type Summary struct {
	PromptVersion string             `json:"promptVersion"`
	Model         string             `json:"model"`
	Cases         int                `json:"cases"`
	PassRate      float64            `json:"passRate"`
	AvgScore      float64            `json:"avgScore"`
	Metrics       map[string]float64 `json:"metrics"` // 各检查项的平均分
	AvgLatencyMS  float64            `json:"avgLatencyMs"`
	AvgTokens     float64            `json:"avgTokens"`
	Results       []CaseResult       `json:"results"`
	StartedAt     time.Time          `json:"startedAt"`
}

var (
	reCite   = regexp.MustCompile(`\[(\d{1,2})\]`)
	refusals = []string{"没有找到", "不确定", "不知道", "无法回答", "没有相关", "暂无相关"}
)

// Run 用指定提示词版本跑完整个评测集。version 为空表示生效版本。
func Run(ctx context.Context, a *agent.Agent, cases []Case, version string) Summary {
	sum := Summary{PromptVersion: version, Model: a.Model.Name(), Cases: len(cases), Metrics: map[string]float64{}, StartedAt: time.Now().UTC()}
	counts := map[string]int{}
	for _, c := range cases {
		res, used := runCase(ctx, a, c, version)
		if sum.PromptVersion == "" {
			sum.PromptVersion = used
		}
		sum.Results = append(sum.Results, res)
		for k, v := range res.Checks {
			sum.Metrics[k] += v
			counts[k]++
		}
		sum.AvgScore += res.Score
		sum.AvgLatencyMS += float64(res.DurationMS)
		sum.AvgTokens += float64(res.Tokens)
		if res.Pass {
			sum.PassRate++
		}
	}
	if n := float64(len(cases)); n > 0 {
		sum.PassRate /= n
		sum.AvgScore /= n
		sum.AvgLatencyMS /= n
		sum.AvgTokens /= n
	}
	for k := range sum.Metrics {
		sum.Metrics[k] = round(sum.Metrics[k] / float64(counts[k]))
	}
	sum.PassRate, sum.AvgScore = round(sum.PassRate), round(sum.AvgScore)
	sum.AvgLatencyMS, sum.AvgTokens = math.Round(sum.AvgLatencyMS), math.Round(sum.AvgTokens)
	return sum
}

func runCase(ctx context.Context, a *agent.Agent, c Case, version string) (CaseResult, string) {
	res := CaseResult{ID: c.ID, Question: c.Question, Checks: map[string]float64{}}
	run, err := a.Chat(ctx, agent.Input{Agent: c.Agent, Question: c.Question, PromptVersion: version, DryRunWrites: true, Kind: "eval"}, nil)
	if err != nil {
		res.Error = err.Error()
		return res, version
	}
	res.Answer, res.Tools, res.Tokens, res.DurationMS = run.Answer, run.ToolsUsed, run.Trace.Tokens, run.Trace.DurationMS
	seen := map[string]bool{}
	for _, h := range run.Citations {
		if !seen[h.Source] {
			seen[h.Source] = true
			res.Sources = append(res.Sources, h.Source)
		}
	}
	res.Checks = Score(c.Expect, run.Answer, run.ToolsUsed, run.Citations)
	res.Score, res.Pass = aggregate(res.Checks)
	return res, run.PromptVersion
}

// Score 按期望逐项打分（0~1），未要求的项不出现在结果里。
func Score(exp Expect, answer string, toolsUsed []string, cites []rag.Hit) map[string]float64 {
	checks := map[string]float64{}
	if exp.Tool != "" {
		checks["tool"] = 0
		for _, t := range toolsUsed {
			if t == exp.Tool {
				checks["tool"] = 1
			}
		}
	}
	if len(exp.Sources) > 0 {
		hit := 0
		for _, want := range exp.Sources {
			for _, h := range cites {
				if h.Source == want {
					hit++
					break
				}
			}
		}
		checks["retrieval"] = float64(hit) / float64(len(exp.Sources))
	}
	if len(exp.Keywords) > 0 {
		hit := 0
		low := strings.ToLower(answer)
		for _, k := range exp.Keywords {
			if strings.Contains(low, strings.ToLower(k)) {
				hit++
			}
		}
		checks["keywords"] = float64(hit) / float64(len(exp.Keywords))
	}
	if exp.Citation {
		checks["citation"] = 0
		for _, m := range reCite.FindAllStringSubmatch(answer, -1) {
			var n int
			fmt.Sscanf(m[1], "%d", &n)
			if n >= 1 && n <= len(cites) {
				checks["citation"] = 1
				break
			}
		}
	}
	refused := false
	for _, r := range refusals {
		if strings.Contains(answer, r) {
			refused = true
		}
	}
	if exp.Refuse {
		checks["refusal"] = b2f(refused)
	} else if len(exp.Keywords) > 0 || len(exp.Sources) > 0 {
		// 有资料可答的问题不应该拒答
		checks["no_false_refusal"] = b2f(!refused)
	}
	return checks
}

// aggregate 计算总分；所有检查项满分（关键词至少 60%）才算通过。
func aggregate(checks map[string]float64) (float64, bool) {
	if len(checks) == 0 {
		return 0, false
	}
	total, pass := 0.0, true
	for k, v := range checks {
		total += v
		if (k == "keywords" && v < 0.6) || (k != "keywords" && v < 1) {
			pass = false
		}
	}
	return round(total / float64(len(checks))), pass
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func round(x float64) float64 { return math.Round(x*1000) / 1000 }

// Compare 把多个版本的汇总做成 Markdown 对比表。
func Compare(sums []Summary) string {
	keys := map[string]bool{}
	for _, s := range sums {
		for k := range s.Metrics {
			keys[k] = true
		}
	}
	var metrics []string
	for k := range keys {
		metrics = append(metrics, k)
	}
	sort.Strings(metrics)
	var b strings.Builder
	b.WriteString("| 指标 |")
	for _, s := range sums {
		fmt.Fprintf(&b, " %s |", s.PromptVersion)
	}
	b.WriteString("\n|---|")
	for range sums {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	row := func(name string, f func(Summary) string) {
		fmt.Fprintf(&b, "| %s |", name)
		for _, s := range sums {
			fmt.Fprintf(&b, " %s |", f(s))
		}
		b.WriteString("\n")
	}
	pct := func(x float64) string { return fmt.Sprintf("%.0f%%", x*100) }
	row("通过率", func(s Summary) string { return pct(s.PassRate) })
	row("平均得分", func(s Summary) string { return fmt.Sprintf("%.3f", s.AvgScore) })
	names := map[string]string{"tool": "工具选择准确率", "retrieval": "检索召回率", "keywords": "关键词命中率", "citation": "引用率", "refusal": "拒答正确率", "no_false_refusal": "不误拒率"}
	for _, m := range metrics {
		label := names[m]
		if label == "" {
			label = m
		}
		mm := m
		row(label, func(s Summary) string {
			if v, ok := s.Metrics[mm]; ok {
				return pct(v)
			}
			return "-"
		})
	}
	row("平均延迟", func(s Summary) string { return fmt.Sprintf("%.0f ms", s.AvgLatencyMS) })
	row("平均 token", func(s Summary) string { return fmt.Sprintf("%.0f", s.AvgTokens) })
	return b.String()
}

// RetrievalResult 是一种检索策略的效果。
type RetrievalResult struct {
	Mode   string  `json:"mode"`
	Recall float64 `json:"recallAtK"`
	MRR    float64 `json:"mrr"`
	K      int     `json:"k"`
}

// Retrieval 对比 vector / keyword / hybrid 三种检索策略在评测集上的 Recall@K 与 MRR。
func Retrieval(ctx context.Context, kb *rag.KB, cases []Case, k int) ([]RetrievalResult, error) {
	var out []RetrievalResult
	for _, mode := range []string{"vector", "keyword", "hybrid"} {
		res := RetrievalResult{Mode: mode, K: k}
		n := 0
		for _, c := range cases {
			if len(c.Expect.Sources) == 0 {
				continue
			}
			n++
			hits, err := kb.Search(ctx, c.Question, rag.SearchOptions{TopK: k, Mode: mode})
			if err != nil {
				return nil, err
			}
			rank := 0
			for i, h := range hits {
				for _, want := range c.Expect.Sources {
					if h.Source == want && rank == 0 {
						rank = i + 1
					}
				}
			}
			if rank > 0 {
				res.Recall++
				res.MRR += 1 / float64(rank)
			}
		}
		if n > 0 {
			res.Recall, res.MRR = round(res.Recall/float64(n)), round(res.MRR/float64(n))
		}
		out = append(out, res)
	}
	return out, nil
}
