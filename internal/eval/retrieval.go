package eval

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
)

// RetrievalConfig 是一种要评测的检索方式。
type RetrievalConfig struct {
	Mode   string `json:"mode"`   // hybrid | vector | keyword
	Rerank string `json:"rerank"` // none | local | llm | api
}

// Label 用于展示，例如 hybrid+local。
func (c RetrievalConfig) Label() string {
	if c.Rerank == "" || c.Rerank == rag.RerankNone {
		return c.Mode
	}
	return c.Mode + "+" + c.Rerank
}

// DefaultRetrievalConfigs 是默认对比的检索方式。
var DefaultRetrievalConfigs = []RetrievalConfig{
	{Mode: "vector", Rerank: rag.RerankNone},
	{Mode: "keyword", Rerank: rag.RerankNone},
	{Mode: "hybrid", Rerank: rag.RerankNone},
	{Mode: "hybrid", Rerank: rag.RerankLocal},
}

// RetrievalResult 是一种检索方式在评测集上的召回效果。
type RetrievalResult struct {
	Label  string `json:"label"`
	Mode   string `json:"mode"`
	Rerank string `json:"rerank"`
	K      int    `json:"k"`
	Cases  int    `json:"cases"`
	// Recall 是 Recall@K：期望文档出现在前 K 条里的比例。
	Recall float64 `json:"recallAtK"`
	// Hit1 是第一条就命中期望文档的比例。
	Hit1 float64 `json:"hitAt1"`
	// MRR 是期望文档名次倒数的平均值。
	MRR float64 `json:"mrr"`
	// Evidence 是前 K 条片段里包含期望原文的比例（只统计填写了 evidence 的用例）。
	Evidence      float64      `json:"evidenceRecall"`
	EvidenceCases int          `json:"evidenceCases"`
	AvgLatencyMS  float64      `json:"avgLatencyMs"`
	Error         string       `json:"error,omitempty"`
	PerCase       []CaseRecall `json:"perCase"`
}

// CaseRecall 是单条用例的检索结果，便于找出没召回的问题。
type CaseRecall struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Expected []string `json:"expected"`
	Rank     int      `json:"rank"` // 期望文档的最好名次，0 表示前 K 条里没有
	// Evidence 是找到的期望原文条数 / 总条数。
	Evidence float64  `json:"evidence"`
	Got      []string `json:"got"` // 前 K 条的来源
}

// RetrievalCases 返回填写了期望来源的用例。
func RetrievalCases(cases []Case) []Case {
	var out []Case
	for _, c := range cases {
		if len(c.Expect.Sources) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// Retrieval 在评测集上对比多种检索方式的 Recall@K、Hit@1、MRR 和原文命中率。
func Retrieval(ctx context.Context, kb *rag.KB, cases []Case, k int, configs []RetrievalConfig) ([]RetrievalResult, error) {
	cases = RetrievalCases(cases)
	if len(cases) == 0 {
		return nil, errors.New("评测集里没有填写期望来源（expect.sources）的用例")
	}
	if len(configs) == 0 {
		configs = DefaultRetrievalConfigs
	}
	var out []RetrievalResult
	for _, cfg := range configs {
		if cfg.Mode == "" {
			cfg.Mode = "hybrid"
		}
		if cfg.Rerank == "" {
			cfg.Rerank = rag.RerankNone
		}
		res := RetrievalResult{Label: cfg.Label(), Mode: cfg.Mode, Rerank: cfg.Rerank, K: k, Cases: len(cases), PerCase: []CaseRecall{}}
		var took time.Duration
		for _, c := range cases {
			start := time.Now()
			// MinScore 用 -1：评测召回能力本身，不受拒答阈值影响
			hits, tr, err := kb.SearchDebug(ctx, c.Question, rag.SearchOptions{TopK: k, Mode: cfg.Mode, Rerank: cfg.Rerank, MinScore: -1})
			took += time.Since(start)
			if err != nil {
				return nil, fmt.Errorf("%s：%w", cfg.Label(), err)
			}
			if tr != nil && tr.RerankErr != "" && res.Error == "" {
				res.Error = "重排失败，已按融合排序计算：" + tr.RerankErr
			}
			cr := scoreRetrieval(c, hits)
			if cr.Rank > 0 {
				res.Recall++
				res.MRR += 1 / float64(cr.Rank)
				if cr.Rank == 1 {
					res.Hit1++
				}
			}
			if len(c.Expect.Evidence) > 0 {
				res.EvidenceCases++
				res.Evidence += cr.Evidence
			}
			res.PerCase = append(res.PerCase, cr)
		}
		n := float64(len(cases))
		res.Recall, res.Hit1, res.MRR = round(res.Recall/n), round(res.Hit1/n), round(res.MRR/n)
		if res.EvidenceCases > 0 {
			res.Evidence = round(res.Evidence / float64(res.EvidenceCases))
		}
		res.AvgLatencyMS = math.Round(float64(took.Microseconds())/n/10) / 100
		out = append(out, res)
	}
	return out, nil
}

func scoreRetrieval(c Case, hits []rag.Hit) CaseRecall {
	cr := CaseRecall{ID: c.ID, Question: c.Question, Expected: c.Expect.Sources, Got: []string{}}
	for i, h := range hits {
		cr.Got = append(cr.Got, h.Source)
		for _, want := range c.Expect.Sources {
			if h.Source == want && cr.Rank == 0 {
				cr.Rank = i + 1
			}
		}
	}
	if len(c.Expect.Evidence) > 0 {
		var all strings.Builder
		for _, h := range hits {
			all.WriteString(squash(h.Heading + h.Text))
		}
		found := 0
		for _, e := range c.Expect.Evidence {
			if strings.Contains(all.String(), squash(e)) {
				found++
			}
		}
		cr.Evidence = round(float64(found) / float64(len(c.Expect.Evidence)))
	}
	return cr
}

// squash 去掉空白，避免换行和空格影响原文匹配。
func squash(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// ChunkingResult 是一种切分配置的效果。
type ChunkingResult struct {
	Chunk    rag.ChunkOptions `json:"chunk"`
	Label    string           `json:"label"`
	Chunks   int              `json:"chunks"`
	AvgRunes float64          `json:"avgRunes"`
	BuildMS  float64          `json:"buildMs"`
	RetrievalResult
}

// DefaultChunkConfigs 是默认对比的切分配置。
var DefaultChunkConfigs = []rag.ChunkOptions{
	{Strategy: rag.StrategyHeading, MaxRunes: 360, Overlap: 60},
	{Strategy: rag.StrategySentence, MaxRunes: 360, Overlap: 60},
	{Strategy: rag.StrategyFixed, MaxRunes: 360, Overlap: 60},
	{Strategy: rag.StrategyHeading, MaxRunes: 160, Overlap: 30},
}

// Chunking 用每种切分配置在内存里重建知识库，再用同一种检索方式评测召回效果。
func Chunking(ctx context.Context, kb *rag.KB, cases []Case, k int, cfg RetrievalConfig, chunks []rag.ChunkOptions) ([]ChunkingResult, error) {
	if len(chunks) == 0 {
		chunks = DefaultChunkConfigs
	}
	if len(chunks) > 6 {
		return nil, errors.New("一次最多对比 6 种切分配置")
	}
	var out []ChunkingResult
	for _, co := range chunks {
		co, err := co.Normalize()
		if err != nil {
			return nil, err
		}
		start := time.Now()
		sb, err := kb.Sandbox(ctx, co)
		if err != nil {
			return nil, err
		}
		built := time.Since(start)
		res, err := Retrieval(ctx, sb, cases, k, []RetrievalConfig{cfg})
		if err != nil {
			return nil, err
		}
		cr := ChunkingResult{Chunk: co, Label: co.String(), BuildMS: math.Round(float64(built.Microseconds())/10) / 100, RetrievalResult: res[0]}
		info := sb.Info()
		cr.Chunks, _ = info["chunks"].(int)
		docs, _ := sb.Documents(ctx)
		total := 0
		for _, d := range docs {
			ch, _ := sb.DocChunks(d.ID)
			for _, c := range ch {
				total += len([]rune(c.Text))
			}
		}
		if cr.Chunks > 0 {
			cr.AvgRunes = math.Round(float64(total) / float64(cr.Chunks))
		}
		out = append(out, cr)
	}
	return out, nil
}
