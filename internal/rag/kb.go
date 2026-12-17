package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// Hit 是一条检索结果，N 是在本次回答中的引用编号。
type Hit struct {
	N        int     `json:"n"`
	ChunkID  string  `json:"chunkId"`
	DocID    string  `json:"docId"`
	Title    string  `json:"title"`
	Source   string  `json:"source"`
	Heading  string  `json:"heading,omitempty"`
	Text     string  `json:"text"`
	Score    float64 `json:"score"`  // 相关度 0~1：向量相似度与关键词覆盖率的综合
	Vector   float64 `json:"vector"` // 向量余弦相似度
	Keyword  float64 `json:"keyword"`
	Coverage float64 `json:"coverage"`
}

// SearchOptions 控制检索。
type SearchOptions struct {
	TopK int
	// Mode: hybrid（默认）| vector | keyword，便于在评测中对比检索策略。
	Mode string
	// MinScore 过滤低相关结果。
	MinScore float64
}

// KB 是知识库：组合向量存储、Embedding 模型和内存 BM25 索引。
type KB struct {
	// Namespace 是所属工作空间，参与生成文档 ID，保证不同空间导入同一来源时互不覆盖。
	Namespace string

	store    Store
	embedder llm.Embedder
	chunkOpt ChunkOptions

	mu    sync.RWMutex
	bm25  *bm25Index
	docs  map[string]Document
	ready bool
}

// NewKB 创建知识库并从存储加载关键词索引。
func NewKB(ctx context.Context, store Store, embedder llm.Embedder) (*KB, error) {
	kb := &KB{store: store, embedder: embedder, chunkOpt: DefaultChunkOptions}
	return kb, kb.reload(ctx)
}

func (kb *KB) reload(ctx context.Context) error {
	chunks, err := kb.store.Chunks(ctx)
	if err != nil {
		return err
	}
	docs, err := kb.store.Documents(ctx)
	if err != nil {
		return err
	}
	idx := newBM25(chunks)
	m := map[string]Document{}
	for _, d := range docs {
		m[d.ID] = d
	}
	kb.mu.Lock()
	kb.bm25, kb.docs, kb.ready = idx, m, true
	kb.mu.Unlock()
	return nil
}

// Info 返回知识库概况。
func (kb *KB) Info() map[string]any {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return map[string]any{"store": kb.store.Name(), "embedder": kb.embedder.Name(), "documents": len(kb.docs), "chunks": len(kb.bm25.chunks)}
}

// Documents 列出文档。
func (kb *KB) Documents(ctx context.Context) ([]Document, error) { return kb.store.Documents(ctx) }

// DocID 由来源生成稳定 ID：同一来源重复导入会覆盖旧版本。
func DocID(source string) string {
	sum := sha256.Sum256([]byte(source))
	return "doc_" + hex.EncodeToString(sum[:6])
}

// Ingest 导入一篇文档：切分 → 向量化 → 写入存储 → 刷新关键词索引。内容未变化时跳过。
func (kb *KB) Ingest(ctx context.Context, title, source, text string, tags []string) (Document, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Document{}, errors.New("文档内容为空")
	}
	if source == "" {
		source = title
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	}
	sum := sha256.Sum256([]byte(title + "\x00" + text))
	hash := hex.EncodeToString(sum[:])
	id := DocID(source)
	if kb.Namespace != "" {
		id = DocID(kb.Namespace + "\x00" + source)
	}
	kb.mu.RLock()
	old, exists := kb.docs[id]
	kb.mu.RUnlock()
	if exists && old.Hash == hash {
		return old, nil
	}
	pieces := Split(text, kb.chunkOpt)
	inputs := make([]string, len(pieces))
	for i, p := range pieces {
		inputs[i] = embedInput(title, p)
	}
	vecs, err := kb.embedder.Embed(ctx, inputs)
	if err != nil {
		return Document{}, fmt.Errorf("向量化失败: %w", err)
	}
	doc := Document{ID: id, Title: title, Source: source, Tags: tags, Chunks: len(pieces), Runes: textutil.RuneLen(text), Hash: hash, CreatedAt: time.Now().UTC()}
	chunks := make([]Chunk, len(pieces))
	for i, p := range pieces {
		chunks[i] = Chunk{ID: fmt.Sprintf("%s#%03d", id, i), DocID: id, Index: i, Heading: p.Heading, Text: p.Text, Vector: vecs[i]}
	}
	if err := kb.store.Upsert(ctx, doc, chunks); err != nil {
		return Document{}, err
	}
	return doc, kb.reload(ctx)
}

// IngestDir 导入目录下的 .md / .txt 文件。
func (kb *KB) IngestDir(ctx context.Context, dir string) ([]Document, error) {
	var out []Document
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".md" && ext != ".txt" && ext != ".markdown" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		title := firstHeading(string(data))
		doc, err := kb.Ingest(ctx, title, filepath.ToSlash(rel), string(data), nil)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		out = append(out, doc)
		return nil
	})
	return out, err
}

// ErrDocNotFound 表示文档不存在（或不属于当前工作空间）。
var ErrDocNotFound = errors.New("文档不存在")

// Doc 返回一篇文档。
func (kb *KB) Doc(id string) (Document, bool) {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	d, ok := kb.docs[id]
	return d, ok
}

// Delete 删除文档。
func (kb *KB) Delete(ctx context.Context, docID string) error {
	if _, ok := kb.Doc(docID); !ok {
		return ErrDocNotFound
	}
	if err := kb.store.Delete(ctx, docID); err != nil {
		return err
	}
	return kb.reload(ctx)
}

func firstHeading(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(line[2:])
		}
	}
	return ""
}

func embedInput(title string, p Piece) string {
	head := title
	if p.Heading != "" && p.Heading != title {
		head += " > " + p.Heading
	}
	return head + "\n" + p.Text
}

// Search 混合检索：向量召回 + BM25 关键词召回，用 RRF（Reciprocal Rank Fusion）合并排序，
// 再算一个 0~1 的相关度供“资料不足就拒答”使用。
func (kb *KB) Search(ctx context.Context, query string, opt SearchOptions) ([]Hit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("检索内容为空")
	}
	if opt.TopK <= 0 {
		opt.TopK = 4
	}
	if opt.Mode == "" {
		opt.Mode = "hybrid"
	}
	recall := max(opt.TopK*5, 20)

	type cand struct {
		chunk        Chunk
		vec, kw, rrf float64
		vecOK, kwOK  bool
	}
	cands := map[string]*cand{}
	get := func(c Chunk) *cand {
		if x := cands[c.ID]; x != nil {
			return x
		}
		x := &cand{chunk: c}
		cands[c.ID] = x
		return x
	}
	const rrfK = 60.0
	if opt.Mode != "keyword" {
		vecs, err := kb.embedder.Embed(ctx, []string{query})
		if err != nil {
			return nil, fmt.Errorf("向量化问题失败: %w", err)
		}
		res, err := kb.store.VectorSearch(ctx, vecs[0], recall)
		if err != nil {
			return nil, err
		}
		for rank, r := range res {
			c := get(r.Chunk)
			c.vec, c.vecOK = r.Score, true
			c.rrf += 1 / (rrfK + float64(rank+1))
		}
	}
	kb.mu.RLock()
	idx, docs := kb.bm25, kb.docs
	kb.mu.RUnlock()
	qTokens := textutil.Tokens(query)
	if opt.Mode != "vector" {
		for rank, r := range idx.search(qTokens, recall) {
			c := get(r.Chunk)
			c.kw, c.kwOK = r.Score, true
			c.rrf += 1 / (rrfK + float64(rank+1))
		}
	}
	list := make([]*cand, 0, len(cands))
	for _, c := range cands {
		if c.chunk.Text == "" {
			c.chunk = idx.byID[c.chunk.ID]
		}
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].rrf == list[j].rrf {
			return list[i].chunk.ID < list[j].chunk.ID
		}
		return list[i].rrf > list[j].rrf
	})
	var hits []Hit
	for _, c := range list {
		doc := docs[c.chunk.DocID]
		cov := coverage(qTokens, doc.Title+" "+c.chunk.Heading+" "+c.chunk.Text)
		score := 0.5*math.Max(c.vec, 0) + 0.5*cov
		if opt.Mode == "keyword" {
			score = cov
		}
		if score < opt.MinScore {
			continue
		}
		hits = append(hits, Hit{
			N: len(hits) + 1, ChunkID: c.chunk.ID, DocID: c.chunk.DocID, Title: doc.Title, Source: doc.Source,
			Heading: c.chunk.Heading, Text: c.chunk.Text, Score: round3(score), Vector: round3(c.vec), Keyword: round3(c.kw), Coverage: round3(cov),
		})
		if len(hits) >= opt.TopK {
			break
		}
	}
	return hits, nil
}

// coverage 是问题中有区分度的词元（中文二元词、英文单词）在片段里出现的比例。
func coverage(qTokens []string, text string) float64 {
	set := map[string]bool{}
	for _, t := range textutil.Tokens(text) {
		set[t] = true
	}
	total, hit := 0, 0
	seen := map[string]bool{}
	for _, t := range qTokens {
		r := []rune(t)
		if len(r) == 1 && textutil.IsCJK(r[0]) || seen[t] {
			continue
		}
		seen[t] = true
		total++
		if set[t] {
			hit++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(hit) / float64(total)
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

// ---- BM25 ----

type bm25Index struct {
	chunks []Chunk
	byID   map[string]Chunk
	tf     []map[string]int
	length []int
	df     map[string]int
	avgLen float64
}

func newBM25(chunks []Chunk) *bm25Index {
	idx := &bm25Index{chunks: chunks, byID: map[string]Chunk{}, df: map[string]int{}}
	total := 0
	for _, c := range chunks {
		idx.byID[c.ID] = c
		toks := textutil.Tokens(c.Heading + "\n" + c.Text)
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		for t := range tf {
			idx.df[t]++
		}
		idx.tf = append(idx.tf, tf)
		idx.length = append(idx.length, len(toks))
		total += len(toks)
	}
	if len(chunks) > 0 {
		idx.avgLen = float64(total) / float64(len(chunks))
	}
	return idx
}

func (b *bm25Index) search(q []string, k int) []Scored {
	const k1, bb = 1.5, 0.75
	n := float64(len(b.chunks))
	var out []Scored
	for i, c := range b.chunks {
		score := 0.0
		for _, t := range q {
			f := float64(b.tf[i][t])
			if f == 0 {
				continue
			}
			df := float64(b.df[t])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			score += idf * f * (k1 + 1) / (f + k1*(1-bb+bb*float64(b.length[i])/b.avgLen))
		}
		if score > 0 {
			out = append(out, Scored{Chunk: c, Score: score})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].Chunk.ID < out[j].Chunk.ID
		}
		return out[i].Score > out[j].Score
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}
