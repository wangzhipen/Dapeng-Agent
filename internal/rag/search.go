package rag

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// Trace 记录一次检索的完整过程，用于在“检索调试”页面逐步查看：
// 问题改写与切词、向量和关键词各自召回了什么、融合后的排序、重排前后的变化、上下文扩展，以及最终为什么留下或被丢掉。
type Trace struct {
	Query            string       `json:"query"`
	Rewrite          string       `json:"rewrite,omitempty"`
	RewrittenQueries []string     `json:"rewrittenQueries,omitempty"`
	RewriteErr       string       `json:"rewriteError,omitempty"`
	ContextWindow    int          `json:"contextWindow,omitempty"`
	Tokens           []string     `json:"tokens"` // 参与关键词匹配和覆盖率计算的词元
	Mode             string       `json:"mode"`
	TopK             int          `json:"topK"`
	Recall           int          `json:"recall"` // 每一路召回的条数
	MinScore         float64      `json:"minScore"`
	Rerank           string       `json:"rerank"`
	Reranker         string       `json:"reranker,omitempty"`
	RerankErr        string       `json:"rerankError,omitempty"`
	Embedder         string       `json:"embedder"`
	Store            string       `json:"store"`
	Stages           []Stage      `json:"stages"`
	Candidates       []TraceEntry `json:"candidates"`
}

// Stage 是检索的一个阶段及其耗时。
type Stage struct {
	Name  string  `json:"name"`
	MS    float64 `json:"ms"`
	Count int     `json:"count"`
}

// TraceEntry 是一个候选块在各阶段的名次和分数。名次为 0 表示没有进入该阶段。
type TraceEntry struct {
	ChunkID     string   `json:"chunkId"`
	DocID       string   `json:"docId"`
	Title       string   `json:"title"`
	Source      string   `json:"source"`
	Heading     string   `json:"heading,omitempty"`
	Text        string   `json:"text"`
	VectorRank  int      `json:"vectorRank"`
	Vector      float64  `json:"vector"`
	KeywordRank int      `json:"keywordRank"`
	BM25        float64  `json:"bm25"`
	RRF         float64  `json:"rrf"`
	FusionRank  int      `json:"fusionRank"`
	Coverage    float64  `json:"coverage"`
	Score       float64  `json:"score"`
	RerankRank  int      `json:"rerankRank"`
	Rerank      *float64 `json:"rerank,omitempty"`
	FinalRank   int      `json:"finalRank"`
	Dropped     string   `json:"dropped,omitempty"` // 没进入最终结果的原因
	Matched     []string `json:"matched"`           // 命中的问题词元
}

// Search 检索：可选查询改写 → 向量召回 + BM25 关键词召回 → RRF 融合 → 相关度过滤 → （可选）重排 → 取前 K 条 → （可选）相邻上下文扩展。
func (kb *KB) Search(ctx context.Context, query string, opt SearchOptions) ([]Hit, error) {
	hits, _, err := kb.search(ctx, query, opt, false)
	return hits, err
}

// SearchDebug 和 Search 一样，同时返回完整的检索过程。
func (kb *KB) SearchDebug(ctx context.Context, query string, opt SearchOptions) ([]Hit, *Trace, error) {
	return kb.search(ctx, query, opt, true)
}

func (kb *KB) search(ctx context.Context, query string, opt SearchOptions, debug bool) ([]Hit, *Trace, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil, errors.New("检索内容为空")
	}
	if len(opt.Topics) > 0 && len(ScopeFrom(ctx)) == 0 {
		ctx = WithScope(ctx, opt.Topics)
	}
	cfg := kb.Config()
	st, emb := kb.backend()
	if opt.TopK <= 0 {
		opt.TopK = cfg.TopK
	}
	if opt.Mode == "" {
		opt.Mode = cfg.Mode
	}
	if opt.Rerank == "" {
		opt.Rerank = cfg.Rerank
	}
	if opt.Candidates <= 0 {
		opt.Candidates = cfg.Candidates
	}
	opt.Candidates = max(opt.Candidates, opt.TopK)
	if opt.Rewrite == "" {
		opt.Rewrite = cfg.QueryRewrite
		if opt.Rewrite == "" {
			opt.Rewrite = RewriteNone
		}
	}
	win := opt.ContextWindow
	switch {
	case win < 0:
		win = 0
	case win == 0:
		win = cfg.ContextWindow
	}
	if win > 2 {
		win = 2
	}
	switch {
	case opt.MinScore < 0:
		opt.MinScore = 0
	case opt.MinScore == 0:
		opt.MinScore = cfg.MinScore
	}
	switch opt.Mode {
	case "hybrid", "vector", "keyword":
	default:
		return nil, nil, fmt.Errorf("未知的检索方式 %q", opt.Mode)
	}
	if !slices.Contains(RewriteModes, opt.Rewrite) {
		return nil, nil, fmt.Errorf("未知的查询改写方式 %q", opt.Rewrite)
	}
	recall := max(opt.TopK*5, 20, opt.Candidates)
	// 看不到的文档在召回时就去掉，连检索调试里也不出现；有受限文档时多召回一些，免得结果变少
	see := kb.visibleFunc(ctx)
	if in := kb.scopeFunc(ctx); in != nil {
		// 智能体限定了知识范围：范围外的文档当作看不到；范围可能很窄，多召回一些
		recall *= 2
		if see == nil {
			see = in
		} else {
			vis := see
			see = func(id string) bool { return vis(id) && in(id) }
		}
	}
	if see != nil {
		recall *= 2
	}

	tr := &Trace{Query: query, Rewrite: opt.Rewrite, ContextWindow: win, Mode: opt.Mode, TopK: opt.TopK, Recall: recall, MinScore: opt.MinScore, Rerank: opt.Rerank, Embedder: emb.Name(), Store: st.Name()}
	clock := time.Now()
	stage := func(name string, n int) {
		now := time.Now()
		tr.Stages = append(tr.Stages, Stage{Name: name, MS: math.Round(float64(now.Sub(clock).Microseconds())/10) / 100, Count: n})
		clock = now
	}

	// 可选：查询改写与多查询扩展（口语规整 / LLM 指代消解与子查询生成）
	queries := []string{query}
	switch opt.Rewrite {
	case RewriteRules:
		queries = ExpandQueryRules(query)
		if len(queries) > 1 {
			tr.RewrittenQueries = queries[1:]
		}
		stage("查询改写（规则）", len(queries))
	case RewriteLLM:
		hist := opt.History
		if len(hist) == 0 {
			hist = HistoryFrom(ctx)
		}
		qs, err := ExpandQueryLLM(ctx, kb.curModel(), query, hist)
		if err != nil {
			tr.RewriteErr = err.Error()
			slog.Warn("查询改写失败，退回规则改写", "err", err)
		}
		if len(qs) > 0 {
			queries = qs
		}
		if len(queries) > 1 {
			tr.RewrittenQueries = queries[1:]
		}
		stage("查询改写（模型）", len(queries))
	}

	cands := map[string]*TraceEntry{}
	get := func(c Chunk) *TraceEntry {
		if x := cands[c.ID]; x != nil {
			return x
		}
		x := &TraceEntry{ChunkID: c.ID, DocID: c.DocID, Heading: c.Heading, Text: c.Text}
		cands[c.ID] = x
		return x
	}
	const rrfK = 60.0
	if opt.Mode != "keyword" {
		vecs, err := emb.Embed(ctx, queries)
		if err != nil {
			return nil, nil, fmt.Errorf("向量化问题失败: %w", err)
		}
		stage("问题向量化", len(queries))
		vecTotal := 0
		for qi, vec := range vecs {
			res, err := st.VectorSearch(ctx, vec, recall)
			if err != nil {
				return nil, nil, err
			}
			if see != nil {
				res = slices.DeleteFunc(res, func(r Scored) bool { return !see(r.Chunk.DocID) })
			}
			weight := 1.0
			if qi > 0 {
				weight = 0.7
			}
			for rank, r := range res {
				c := get(r.Chunk)
				score := round3(r.Score)
				if c.VectorRank == 0 || rank+1 < c.VectorRank {
					c.VectorRank = rank + 1
				}
				if score > c.Vector {
					c.Vector = score
				}
				c.RRF += weight / (rrfK + float64(rank+1))
			}
			vecTotal += len(res)
		}
		stage("向量召回", vecTotal)
	}
	kb.mu.RLock()
	idx, docs := kb.bm25, kb.docs
	kb.mu.RUnlock()
	qTokens := textutil.Tokens(query)
	allTokens := append([]string(nil), qTokens...)
	for _, eq := range queries[1:] {
		allTokens = append(allTokens, textutil.Tokens(eq)...)
	}
	tr.Tokens = significant(allTokens)
	if opt.Mode != "vector" {
		kwTotal := 0
		for qi, qstr := range queries {
			toks := qTokens
			weight := 1.0
			if qi > 0 {
				toks = textutil.Tokens(qstr)
				weight = 0.7
			}
			res := idx.search(toks, recall)
			if see != nil {
				res = slices.DeleteFunc(res, func(r Scored) bool { return !see(r.Chunk.DocID) })
			}
			for rank, r := range res {
				c := get(r.Chunk)
				score := round3(r.Score)
				if c.KeywordRank == 0 || rank+1 < c.KeywordRank {
					c.KeywordRank = rank + 1
				}
				if score > c.BM25 {
					c.BM25 = score
				}
				c.RRF += weight / (rrfK + float64(rank+1))
			}
			kwTotal += len(res)
		}
		stage("关键词召回（BM25）", kwTotal)
	}

	list := make([]*TraceEntry, 0, len(cands))
	for _, c := range cands {
		if c.Text == "" {
			ch := idx.byID[c.ChunkID]
			c.Text, c.Heading = ch.Text, ch.Heading
		}
		doc := docs[c.DocID]
		c.Title, c.Source = doc.Title, doc.Source
		full := doc.Title + " " + c.Heading + " " + c.Text
		cov := coverage(qTokens, full)
		if len(queries) > 1 {
			for _, eq := range queries[1:] {
				if ec := coverage(textutil.Tokens(eq), full) * 0.85; ec > cov {
					cov = ec
				}
			}
		}
		c.Coverage = round3(cov)
		c.Matched = matched(tr.Tokens, full)
		switch opt.Mode {
		case "keyword":
			c.Score = c.Coverage
		case "hybrid":
			// 仅当片段未被向量路召回（VectorRank==0）且有效词覆盖率足够（Coverage>=0.25）时，
			// 用归一化 BM25 补足语义分，既防止精确编号/专有名词漏网，又不会把无关查询误抬高。
			sem := math.Max(c.Vector, 0)
			if c.VectorRank == 0 && c.BM25 > 0 && c.Coverage >= 0.25 {
				bm25Norm := c.BM25 / (c.BM25 + 6.0)
				sem = math.Max(sem, bm25Norm*c.Coverage)
			}
			c.Score = round3(0.5*sem + 0.5*c.Coverage)
		default:
			c.Score = round3(0.5*math.Max(c.Vector, 0) + 0.5*c.Coverage)
		}
		c.RRF = math.Round(c.RRF*1e5) / 1e5
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].RRF == list[j].RRF {
			return list[i].ChunkID < list[j].ChunkID
		}
		return list[i].RRF > list[j].RRF
	})
	var kept []*TraceEntry
	for i, c := range list {
		c.FusionRank = i + 1
		if c.Score < opt.MinScore {
			c.Dropped = fmt.Sprintf("相关度 %.2f 低于最低要求 %.2f", c.Score, opt.MinScore)
			continue
		}
		kept = append(kept, c)
	}
	if opt.Mode == "hybrid" {
		stage("RRF 融合排序", len(list))
	} else {
		stage("排序", len(list))
	}

	if rr, err := kb.reranker(opt.Rerank); err != nil {
		tr.RerankErr = err.Error()
	} else if rr != nil && len(kept) > 0 {
		tr.Reranker = rr.Name()
		pool := kept
		if len(pool) > opt.Candidates {
			for _, c := range pool[opt.Candidates:] {
				c.Dropped = fmt.Sprintf("融合排名第 %d，没进入前 %d 条重排候选", c.FusionRank, opt.Candidates)
			}
			pool = pool[:opt.Candidates]
		}
		in := make([]Candidate, len(pool))
		for i, c := range pool {
			in[i] = Candidate{Title: c.Title, Heading: c.Heading, Text: c.Text}
		}
		scores, err := rr.Rerank(ctx, query, in)
		if err == nil && len(scores) != len(pool) {
			err = errors.New("重排结果条数不对")
		}
		if err != nil {
			// 重排失败不影响回答，退回融合排序
			tr.RerankErr = err.Error()
			slog.Warn("重排失败，使用融合排序", "reranker", rr.Name(), "err", err)
		} else {
			for i, c := range pool {
				v := scores[i]
				c.Rerank = &v
			}
			sort.SliceStable(pool, func(i, j int) bool { return *pool[i].Rerank > *pool[j].Rerank })
			for i, c := range pool {
				c.RerankRank = i + 1
			}
			kept = pool
		}
		stage("重排（"+rr.Name()+"）", len(pool))
	}

	hits := []Hit{}
	docCount := map[string]int{}
	for _, c := range kept {
		if c.Dropped != "" {
			continue
		}
		if opt.MaxPerDoc > 0 && docCount[c.DocID] >= opt.MaxPerDoc {
			c.Dropped = fmt.Sprintf("同一文档已入选 %d 条", opt.MaxPerDoc)
			continue
		}
		if len(hits) >= opt.TopK {
			c.Dropped = fmt.Sprintf("排在第 %d 条之后", opt.TopK)
			continue
		}
		docCount[c.DocID]++
		c.FinalRank = len(hits) + 1
		hits = append(hits, Hit{
			N: c.FinalRank, ChunkID: c.ChunkID, DocID: c.DocID, Title: c.Title, Source: c.Source,
			Heading: c.Heading, Text: c.Text, Score: c.Score, Vector: c.Vector, Keyword: c.BM25, Coverage: c.Coverage, Rerank: c.Rerank,
		})
	}
	stage("取前 K 条", len(hits))
	if win > 0 && len(hits) > 0 {
		hits = expandContext(hits, idx, win)
		stage("上下文扩展", len(hits))
	}
	if !debug {
		return hits, nil, nil
	}
	// 调试结果按最终名次 → 重排名次 → 融合名次排序，最多保留 50 条
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if (a.FinalRank > 0) != (b.FinalRank > 0) {
			return a.FinalRank > 0
		}
		if a.FinalRank != b.FinalRank {
			return a.FinalRank < b.FinalRank
		}
		if (a.RerankRank > 0) != (b.RerankRank > 0) {
			return a.RerankRank > 0
		}
		if a.RerankRank != b.RerankRank {
			return a.RerankRank < b.RerankRank
		}
		return a.FusionRank < b.FusionRank
	})
	if len(list) > 50 {
		list = list[:50]
	}
	for _, c := range list {
		if c.FinalRank == 0 && c.Dropped == "" {
			c.Dropped = "没有进入最终结果"
		}
		tr.Candidates = append(tr.Candidates, *c)
	}
	return hits, tr, nil
}

// significant 去掉单个汉字和重复，留下有区分度的词元。
func significant(tokens []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tokens {
		r := []rune(t)
		if len(r) == 1 && textutil.IsCJK(r[0]) || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func matched(tokens []string, text string) []string {
	set := map[string]bool{}
	for _, t := range textutil.Tokens(text) {
		set[t] = true
	}
	out := []string{}
	for _, t := range tokens {
		if set[t] {
			out = append(out, t)
		}
	}
	return out
}
