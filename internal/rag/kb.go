package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/wangzhipen/Dapeng-Agent/internal/docparse"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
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
	// Rerank 是重排模型给的相关度（0~1），只有开启重排时才有。
	Rerank *float64 `json:"rerank,omitempty"`
}

// SearchOptions 控制检索。未填写的项使用知识库的检索配置（见 Config）。
type SearchOptions struct {
	TopK int
	// Mode: hybrid | vector | keyword，便于在评测中对比检索策略。
	Mode string
	// MinScore 过滤低相关结果；小于 0 表示不过滤。
	MinScore float64
	// Rerank: none | local | llm | api。
	Rerank string
	// Candidates 是送去重排的候选数。
	Candidates int
	// Rewrite: none | rules | llm；空表示沿用知识库配置。
	Rewrite string
	// ContextWindow 相邻同章节块扩展半径（1 或 2）；0 沿用配置，< 0 强制关闭。
	ContextWindow int
	// Topics 显式限定只检索这些分类（当 ctx 未设置 WithScope 时生效，供 API 与 agent-py 透传智能体知识范围）。
	Topics []string
	// MaxPerDoc 限制同一篇文档最多入选多少条（<= 0 不限制），避免长文档垄断 TopK。
	MaxPerDoc int
	// History 最近对话片段，用于 llm 查询改写时的指代消解。
	History []string
}

// KB 是知识库：组合向量存储、Embedding 模型和内存 BM25 索引。
type KB struct {
	// Namespace 是所属工作空间，参与生成文档 ID，保证不同空间导入同一来源时互不覆盖。
	Namespace string

	// store 和 embedder 可以在运行中整体替换（换向量模型后不用重启），读写用 bmu 保护，用 curStore / curEmbedder 读。
	bmu      sync.RWMutex
	store    Store
	embedder llm.Embedder

	// sources 保存文档原文，用于换切分策略后重建索引；为 nil 时不保存。
	sources *store.Collection
	// meta 保存检索配置；为 nil 时配置只在内存里。
	meta *store.Collection
	// rerankers 按重排方式提供实现，由应用注入（llm / api 依赖平台的模型配置）。
	rerankers func(mode string) (Reranker, error)
	// model 是本空间的对话模型（用于 llm 查询改写），可为 nil。
	model llm.ChatModel

	mu    sync.RWMutex
	cfg   Config
	bm25  *bm25Index
	docs  map[string]Document
	ready bool

	// access 是设置了可见范围的文档（见 access.go），accessCol 是它的持久化位置。
	access    map[string]Access
	accessCol *store.Collection

	// topics 是管理员补充的文档分类（见 topics.go），topicCol 是它的持久化位置。
	topics   map[string][]string
	topicCol *store.Collection
}

// NewKB 创建知识库并从存储加载关键词索引。
func NewKB(ctx context.Context, st Store, embedder llm.Embedder) (*KB, error) {
	kb := &KB{store: st, embedder: embedder, cfg: DefaultConfig()}
	return kb, kb.reload(ctx)
}

// backend 一次取出存储和向量模型，保证同一次检索、导入用的是同一套。
func (kb *KB) backend() (Store, llm.Embedder) {
	kb.bmu.RLock()
	defer kb.bmu.RUnlock()
	return kb.store, kb.embedder
}

func (kb *KB) curStore() Store {
	kb.bmu.RLock()
	defer kb.bmu.RUnlock()
	return kb.store
}

func (kb *KB) curEmbedder() llm.Embedder {
	kb.bmu.RLock()
	defer kb.bmu.RUnlock()
	return kb.embedder
}

// Rebind 换成新的向量存储和向量模型（换向量模型时用），并按新存储重建关键词索引。
// 新存储里没有的文档要再调用 Reindex 从保存的原文重建。
func (kb *KB) Rebind(ctx context.Context, st Store, emb llm.Embedder) error {
	kb.bmu.Lock()
	kb.store, kb.embedder = st, emb
	kb.bmu.Unlock()
	return kb.reload(ctx)
}

// AttachModel 注入对话模型（支持 Switch 热切换），用于 llm 模式的查询改写。
func (kb *KB) AttachModel(m llm.ChatModel) {
	kb.mu.Lock()
	kb.model = m
	kb.mu.Unlock()
}

func (kb *KB) curModel() llm.ChatModel {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return kb.model
}

func (kb *KB) reload(ctx context.Context) error {
	chunks, err := kb.curStore().Chunks(ctx)
	if err != nil {
		return err
	}
	docs, err := kb.curStore().Documents(ctx)
	if err != nil {
		return err
	}
	m := map[string]Document{}
	for _, d := range docs {
		m[d.ID] = d
	}
	idx := newBM25(chunks, m)
	kb.mu.Lock()
	kb.bm25, kb.docs, kb.ready = idx, m, true
	kb.mu.Unlock()
	return nil
}

// Info 返回知识库概况。
func (kb *KB) Info() map[string]any {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return map[string]any{"store": kb.curStore().Name(), "embedder": kb.curEmbedder().Name(), "documents": len(kb.docs), "chunks": len(kb.bm25.chunks)}
}

// Documents 列出文档。
func (kb *KB) Documents(ctx context.Context) ([]Document, error) { return kb.curStore().Documents(ctx) }

// DocID 由来源生成稳定 ID：同一来源重复导入会覆盖旧版本。
// idOf 返回本空间里某个来源对应的文档 ID。
func (kb *KB) idOf(source string) string {
	if kb.Namespace != "" {
		return DocID(kb.Namespace + "\x00" + source)
	}
	return DocID(source)
}

// ErrDocHidden 表示同名文档已存在但设置了可见范围，当前用户无权覆盖。
var ErrDocHidden = errors.New("已经有一篇同名文档，并且设置了可见范围，你没有权限覆盖它；请换个文件名，或请空间管理员处理")

func DocID(source string) string {
	sum := sha256.Sum256([]byte(source))
	return "doc_" + hex.EncodeToString(sum[:6])
}

// Ingest 导入一篇文档：切分 → 向量化 → 写入存储 → 刷新关键词索引。内容未变化时跳过。
func (kb *KB) Ingest(ctx context.Context, title, source, text string, tags []string) (Document, error) {
	return kb.ingest(ctx, title, source, text, tags, false, time.Time{})
}

// ingest 是导入的实现；force 为 true 时即使内容没变也重新切分（重建索引用），created 非零时沿用原导入时间。
func (kb *KB) ingest(ctx context.Context, title, source, text string, tags []string, force bool, created time.Time) (Document, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Document{}, errors.New("文档内容为空")
	}
	// 疑似密码、密钥先遮盖再入库：检索结果会原样展示给空间里的所有人，也会发给大模型
	text, redacted := RedactSecrets(text)
	if source == "" {
		source = title
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	}
	hash := contentHash(title, text, tags)
	id := kb.idOf(source)
	// 同一来源会覆盖原文档：看不到原文档的人不能借重新上传覆盖它（重建索引用的 ctx 不受限制）
	if !force && !kb.CanSee(ctx, id) {
		return Document{}, ErrDocHidden
	}
	kb.mu.RLock()
	old, exists := kb.docs[id]
	kb.mu.RUnlock()
	if exists && old.Hash == hash && !force {
		// 内容没变就不重新切分；但早期导入的文档没存原文，借这次导入补上，之后才能按新配置重建
		if kb.sources != nil {
			var src source_
			if err := kb.sources.Get(ctx, id, &src); errors.Is(err, store.ErrNotFound) {
				if err := kb.sources.Put(ctx, id, source_{Title: title, Source: source, Tags: tags, Text: text}); err != nil {
					return Document{}, fmt.Errorf("保存原文失败: %w", err)
				}
			}
		}
		return old, nil
	}
	st, emb := kb.backend()
	pieces := kb.Config().Chunk.Chunk(text)
	if len(pieces) == 0 {
		return Document{}, errors.New("文档切分后没有内容")
	}
	inputs := make([]string, len(pieces))
	for i, p := range pieces {
		inputs[i] = embedInput(title, p)
	}
	vecs, err := emb.Embed(ctx, inputs)
	if err != nil {
		return Document{}, fmt.Errorf("向量化失败: %w", err)
	}
	doc := Document{ID: id, Title: title, Source: source, Tags: tags, Chunks: len(pieces), Runes: textutil.RuneLen(text), Hash: hash, CreatedAt: time.Now().UTC(), Redacted: redacted}
	if !created.IsZero() {
		doc.CreatedAt = created
	}
	chunks := make([]Chunk, len(pieces))
	for i, p := range pieces {
		chunks[i] = Chunk{ID: fmt.Sprintf("%s#%03d", id, i), DocID: id, Index: i, Heading: p.Heading, Text: p.Text, Vector: vecs[i]}
	}
	if kb.sources != nil {
		if err := kb.sources.Put(ctx, id, source_{Title: title, Source: source, Tags: tags, Text: text}); err != nil {
			return Document{}, fmt.Errorf("保存原文失败: %w", err)
		}
	}
	if err := st.Upsert(ctx, doc, chunks); err != nil {
		return Document{}, err
	}
	return doc, kb.reload(ctx)
}

func contentHash(title, text string, tags []string) string {
	payload := title + "\x00" + text
	if len(tags) > 0 {
		cp := append([]string(nil), tags...)
		sort.Strings(cp)
		payload += "\x00" + strings.Join(cp, ",")
	}
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// IngestDir 导入目录下所有支持的文件（.md / .txt / .docx / .pdf / .html），
// 解析方式和界面上传一致。解析失败的文件会带上文件名一起报错。
func (kb *KB) IngestDir(ctx context.Context, dir string) ([]Document, error) {
	var out []Document
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !docparse.Supported(path) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		parsed, err := docparse.Parse(ctx, path, data)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		title := parsed.Title
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		}
		doc, err := kb.Ingest(ctx, title, filepath.ToSlash(rel), parsed.Text, nil)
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
	if err := kb.curStore().Delete(ctx, docID); err != nil {
		return err
	}
	if kb.sources != nil {
		if err := kb.sources.Delete(ctx, docID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	kb.forgetAccess(ctx, docID)
	kb.forgetTopics(ctx, docID)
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
	byDoc  map[string][]Chunk
	tf     []map[string]int
	length []int
	df     map[string]int
	avgLen float64
}

func newBM25(chunks []Chunk, docs map[string]Document) *bm25Index {
	idx := &bm25Index{chunks: chunks, byID: map[string]Chunk{}, byDoc: map[string][]Chunk{}, df: map[string]int{}}
	total := 0
	for _, c := range chunks {
		idx.byID[c.ID] = c
		idx.byDoc[c.DocID] = append(idx.byDoc[c.DocID], c)
		// 把文档标题纳入 BM25 索引，避免仅出现在标题里的核心词漏召回
		docTitle := docs[c.DocID].Title
		toks := textutil.Tokens(docTitle + "\n" + c.Heading + "\n" + c.Text)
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
	for docID := range idx.byDoc {
		sort.Slice(idx.byDoc[docID], func(i, j int) bool { return idx.byDoc[docID][i].Index < idx.byDoc[docID][j].Index })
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
