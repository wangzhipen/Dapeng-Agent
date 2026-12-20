package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Config 是一个知识库的检索配置：怎么切分、默认用哪种检索、要不要重排。
type Config struct {
	Chunk ChunkOptions `json:"chunk"`
	// Mode 是默认检索方式：hybrid | vector | keyword。
	Mode string `json:"mode"`
	// TopK 是默认返回条数。
	TopK int `json:"topK"`
	// Rerank 是默认重排方式：none | local | llm | api。
	Rerank string `json:"rerank"`
	// Candidates 是送去重排的候选条数。
	Candidates int `json:"candidates"`
	// MinScore 低于它的结果不返回（0~1，0 表示不过滤）。
	MinScore float64 `json:"minScore"`
	// QueryRewrite 是默认查询改写方式：none | rules | llm。
	QueryRewrite string `json:"queryRewrite,omitempty"`
	// ContextWindow 是命中块向同章节前后扩展的相邻块数（0 不扩展，1 或 2 扩展）。
	ContextWindow int       `json:"contextWindow,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt,omitzero"`
	UpdatedBy     string    `json:"updatedBy,omitempty"`
}

// DefaultConfig 是默认检索配置。
func DefaultConfig() Config {
	// 最低相关度默认 0.1：相关度很低的片段只会带来不相干的引用
	return Config{Chunk: DefaultChunkOptions, Mode: "hybrid", TopK: 4, Rerank: RerankNone, Candidates: 20, MinScore: 0.1, QueryRewrite: RewriteNone, ContextWindow: 0}
}

// ErrInvalidConfig 表示检索配置不合法。
var ErrInvalidConfig = errors.New("检索配置不合法")

// Normalize 补全默认值并校验。
func (c Config) Normalize() (Config, error) {
	d := DefaultConfig()
	var err error
	if c.Chunk, err = c.Chunk.Normalize(); err != nil {
		return c, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if c.Mode == "" {
		c.Mode = d.Mode
	}
	if !slices.Contains([]string{"hybrid", "vector", "keyword"}, c.Mode) {
		return c, fmt.Errorf("%w: 未知的检索方式 %q", ErrInvalidConfig, c.Mode)
	}
	if c.TopK == 0 {
		c.TopK = d.TopK
	}
	if c.TopK < 1 || c.TopK > 20 {
		return c, fmt.Errorf("%w: 返回条数需在 1 到 20 之间", ErrInvalidConfig)
	}
	if c.Rerank == "" {
		c.Rerank = RerankNone
	}
	if !slices.Contains(RerankModes, c.Rerank) {
		return c, fmt.Errorf("%w: 未知的重排方式 %q", ErrInvalidConfig, c.Rerank)
	}
	if c.Candidates == 0 {
		c.Candidates = d.Candidates
	}
	if c.Candidates < c.TopK || c.Candidates > 50 {
		return c, fmt.Errorf("%w: 重排候选数需在返回条数到 50 之间", ErrInvalidConfig)
	}
	if c.MinScore < 0 || c.MinScore >= 1 {
		return c, fmt.Errorf("%w: 最低相关度需在 0 到 1 之间", ErrInvalidConfig)
	}
	if c.QueryRewrite == "" {
		c.QueryRewrite = RewriteNone
	}
	if !slices.Contains(RewriteModes, c.QueryRewrite) {
		return c, fmt.Errorf("%w: 未知的查询改写方式 %q", ErrInvalidConfig, c.QueryRewrite)
	}
	if c.ContextWindow < 0 || c.ContextWindow > 2 {
		return c, fmt.Errorf("%w: 上下文扩展窗口需在 0 到 2 之间", ErrInvalidConfig)
	}
	return c, nil
}

// source_ 是保存下来的文档原文。
type source_ struct {
	Title  string   `json:"title"`
	Source string   `json:"source"`
	Tags   []string `json:"tags,omitempty"`
	Text   string   `json:"text"`
}

// Attach 让知识库把原文和检索配置保存到 sources / meta，并从 meta 读取已保存的配置。
// rerankers 按重排方式返回实现；为 nil 时只支持 none 和 local。
func (kb *KB) Attach(ctx context.Context, sources, meta *store.Collection, rerankers func(string) (Reranker, error)) error {
	kb.sources, kb.meta, kb.rerankers = sources, meta, rerankers
	if meta == nil {
		return nil
	}
	var c Config
	switch err := meta.Get(ctx, "config", &c); {
	case err == nil:
		if c, err = c.Normalize(); err != nil {
			return err
		}
		kb.mu.Lock()
		kb.cfg = c
		kb.mu.Unlock()
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	return nil
}

// Config 返回当前检索配置。
func (kb *KB) Config() Config {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return kb.cfg
}

// SetConfig 保存检索配置。切分方式变了时返回 true，调用方应提示或直接重建索引。
func (kb *KB) SetConfig(ctx context.Context, c Config, by string) (chunkChanged bool, err error) {
	if c, err = c.Normalize(); err != nil {
		return false, err
	}
	c.UpdatedAt, c.UpdatedBy = time.Now().UTC(), by
	if kb.meta != nil {
		if err := kb.meta.Put(ctx, "config", c); err != nil {
			return false, err
		}
	}
	kb.mu.Lock()
	chunkChanged = kb.cfg.Chunk != c.Chunk
	kb.cfg = c
	kb.mu.Unlock()
	return chunkChanged, nil
}

func (kb *KB) reranker(mode string) (Reranker, error) {
	switch mode {
	case RerankNone, "":
		return nil, nil
	case RerankLocal:
		return LocalReranker{}, nil
	}
	if kb.rerankers == nil {
		return nil, fmt.Errorf("没有配置 %s 重排", mode)
	}
	return kb.rerankers(mode)
}

// ReindexResult 是重建索引的结果。
type ReindexResult struct {
	Chunk   ChunkOptions `json:"chunk"`
	Rebuilt []string     `json:"rebuilt"`
	// Missing 是没有保存原文、需要重新导入的文档（在保存原文功能上线之前导入的）。
	Missing []string `json:"missing"`
	Chunks  int      `json:"chunks"`
}

// Reindex 用当前切分配置把所有文档重新切分、向量化。
func (kb *KB) Reindex(ctx context.Context) (ReindexResult, error) {
	res := ReindexResult{Chunk: kb.Config().Chunk, Rebuilt: []string{}, Missing: []string{}}
	docs, err := kb.curStore().Documents(ctx)
	if err != nil {
		return res, err
	}
	srcs, err := kb.allSources(ctx)
	if err != nil {
		return res, err
	}
	created := make(map[string]time.Time, len(docs))
	for _, d := range docs {
		created[d.ID] = d.CreatedAt
		if _, ok := srcs[d.ID]; !ok {
			res.Missing = append(res.Missing, d.Source)
		}
	}
	// 以保存的原文为准：换了向量模型（如 pgvector 换了维度、新表是空的）时，索引里没有的文档也能重建回来
	ids := make([]string, 0, len(srcs))
	for id := range srcs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		src := srcs[id]
		doc, err := kb.ingest(ctx, src.Title, src.Source, src.Text, src.Tags, true, created[id])
		if err != nil {
			return res, fmt.Errorf("%s: %w", src.Source, err)
		}
		if doc.ID != id {
			return res, fmt.Errorf("%s: 文档 ID 不一致", src.Source)
		}
		res.Rebuilt = append(res.Rebuilt, doc.Source)
		res.Chunks += doc.Chunks
	}
	sort.Strings(res.Rebuilt)
	sort.Strings(res.Missing)
	return res, kb.reload(ctx)
}

// DocsWithoutSource 统计索引里有、但没保存原文的文档数（这些文档重建时会被跳过）。
func (kb *KB) DocsWithoutSource(ctx context.Context) (int, error) {
	docs, err := kb.curStore().Documents(ctx)
	if err != nil {
		return 0, err
	}
	srcs, err := kb.allSources(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range docs {
		if _, ok := srcs[d.ID]; !ok {
			n++
		}
	}
	return n, nil
}

// allSources 读出本空间保存的全部原文，按文档 ID 索引。
func (kb *KB) allSources(ctx context.Context) (map[string]source_, error) {
	out := map[string]source_{}
	if kb.sources == nil {
		return out, nil
	}
	list, err := kb.sources.S.List(ctx, kb.sources.Kind, kb.sources.WS, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		var src source_
		if json.Unmarshal(d.Data, &src) == nil && src.Text != "" {
			out[d.ID] = src
		}
	}
	return out, nil
}

// DocChunks 返回一篇文档当前的切分结果（不含向量），用于在界面上查看。
func (kb *KB) DocChunks(id string) ([]Chunk, error) {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	if _, ok := kb.docs[id]; !ok {
		return nil, ErrDocNotFound
	}
	src := kb.bm25.byDoc[id]
	out := make([]Chunk, len(src))
	for i, c := range src {
		c.Vector = nil // 只看内容，不把向量发给前端
		out[i] = c
	}
	return out, nil
}

// Sources 返回全部保存了原文的文档，用于离线对比不同切分策略。
func (kb *KB) Sources(ctx context.Context) ([]SourceDoc, error) {
	srcs, err := kb.allSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SourceDoc, 0, len(srcs))
	for _, src := range srcs {
		out = append(out, SourceDoc{Title: src.Title, Source: src.Source, Text: src.Text})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, nil
}

// SourceDoc 是一篇原文。
type SourceDoc struct {
	Title  string `json:"title"`
	Source string `json:"source"`
	Text   string `json:"text"`
}

// Sandbox 用另一种切分配置在内存里重建一份临时知识库（原文来自当前知识库），
// 用于对比切分策略的效果，不影响正在使用的索引。
func (kb *KB) Sandbox(ctx context.Context, chunk ChunkOptions) (*KB, error) {
	chunk, err := chunk.Normalize()
	if err != nil {
		return nil, err
	}
	srcs, err := kb.Sources(ctx)
	if err != nil {
		return nil, err
	}
	if len(srcs) == 0 {
		return nil, errors.New("知识库里没有保存原文的文档，请先导入或重新导入文档")
	}
	mem, _ := NewMemoryStore("")
	sb, err := NewKB(ctx, mem, kb.curEmbedder())
	if err != nil {
		return nil, err
	}
	cfg := kb.Config()
	cfg.Chunk = chunk
	sb.cfg = cfg
	sb.rerankers = kb.rerankers
	sb.model = kb.curModel()
	sb.Namespace = kb.Namespace
	kb.mu.RLock()
	sb.access = make(map[string]Access, len(kb.access)) // 调参沙箱和正式知识库用同一套可见范围
	for k, v := range kb.access {
		sb.access[k] = v
	}
	sb.topics = make(map[string][]string, len(kb.topics))
	for k, v := range kb.topics {
		sb.topics[k] = v
	}
	kb.mu.RUnlock()
	for _, s := range srcs {
		if _, err := sb.ingest(ctx, s.Title, s.Source, s.Text, nil, true, time.Time{}); err != nil { // 沙箱要装下全部文档，检索时再按可见范围过滤
			return nil, fmt.Errorf("%s: %w", s.Source, err)
		}
	}
	return sb, nil
}

// BackfillDir 给已经导入、但还没保存原文的文档补存原文（只补内容完全一致的文档），
// 让早期导入的示例文档也能重建索引和对比切分策略。不会新增或覆盖文档。
func (kb *KB) BackfillDir(ctx context.Context, dir string) (int, error) {
	if kb.sources == nil {
		return 0, nil
	}
	n := 0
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
		source := filepath.ToSlash(rel)
		title := firstHeading(string(data))
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
		}
		text := strings.TrimSpace(string(data))
		text, _ = RedactSecrets(text)
		id := DocID(source)
		if kb.Namespace != "" {
			id = DocID(kb.Namespace + "\x00" + source)
		}
		doc, ok := kb.Doc(id)
		if !ok || doc.Hash != contentHash(title, text, doc.Tags) {
			return nil
		}
		var src source_
		if err := kb.sources.Get(ctx, id, &src); err == nil {
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := kb.sources.Put(ctx, id, source_{Title: title, Source: source, Tags: doc.Tags, Text: text}); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}
