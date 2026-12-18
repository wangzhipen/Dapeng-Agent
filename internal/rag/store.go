package rag

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// Document 是一篇导入的文档。
type Document struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Source    string    `json:"source"` // 文件名或 URL，作为引用来源展示
	Tags      []string  `json:"tags,omitempty"`
	Chunks    int       `json:"chunks"`
	Runes     int       `json:"runes"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"createdAt"`
	// Redacted 是这次导入自动遮盖的疑似密码、密钥处数（见 RedactSecrets），只在导入接口的返回里有，不入库。
	Redacted int `json:"redacted,omitempty"`
	// Access 是文档的可见范围，只在文档列表接口里返回，不入库（单独保存，见 access.go）。
	Access *Access `json:"access,omitempty"`
	// Topics 是文档的全部分类（目录 + 标签 + 管理员补充的），Extra 是其中管理员补充的部分；只在文档列表接口里返回。
	Topics []string `json:"topics,omitempty"`
	Extra  []string `json:"extraTopics,omitempty"`
}

// Chunk 是文档切分后的一块。
type Chunk struct {
	ID      string    `json:"id"`
	DocID   string    `json:"docId"`
	Index   int       `json:"index"`
	Heading string    `json:"heading"`
	Text    string    `json:"text"`
	Vector  []float32 `json:"vector,omitempty"`
}

// Scored 是带相似度的块。
type Scored struct {
	Chunk Chunk
	Score float64
}

// Store 是向量存储。内置两种实现：MemoryStore（JSON 文件持久化）和 PGStore（PostgreSQL + pgvector）。
type Store interface {
	Upsert(ctx context.Context, doc Document, chunks []Chunk) error
	Delete(ctx context.Context, docID string) error
	Documents(ctx context.Context) ([]Document, error)
	// Chunks 返回全部块（不含向量），用于构建 BM25 关键词索引。
	Chunks(ctx context.Context) ([]Chunk, error)
	VectorSearch(ctx context.Context, vec []float32, k int) ([]Scored, error)
	Name() string
}

// MemoryStore 在内存中做暴力余弦检索，适合几千块以内的知识库；可选持久化到 JSON 文件。
type MemoryStore struct {
	mu     sync.RWMutex
	path   string
	Docs   map[string]Document `json:"docs"`
	Pieces map[string][]Chunk  `json:"chunks"`
}

// NewMemoryStore 创建内存存储；path 非空时启动加载、修改后保存。
func NewMemoryStore(path string) (*MemoryStore, error) {
	s := &MemoryStore{path: path, Docs: map[string]Document{}, Pieces: map[string][]Chunk{}}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(data, s); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

func (s *MemoryStore) Name() string { return "memory" }

func (s *MemoryStore) save() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *MemoryStore) Upsert(_ context.Context, doc Document, chunks []Chunk) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Docs[doc.ID] = doc
	s.Pieces[doc.ID] = chunks
	return s.save()
}

func (s *MemoryStore) Delete(_ context.Context, docID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.Docs, docID)
	delete(s.Pieces, docID)
	return s.save()
}

func (s *MemoryStore) Documents(_ context.Context) ([]Document, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Document, 0, len(s.Docs))
	for _, d := range s.Docs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryStore) Chunks(_ context.Context) ([]Chunk, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Chunk
	for _, cs := range s.Pieces {
		for _, c := range cs {
			c.Vector = nil
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *MemoryStore) VectorSearch(_ context.Context, vec []float32, k int) ([]Scored, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Scored
	for _, cs := range s.Pieces {
		for _, c := range cs {
			out = append(out, Scored{Chunk: c, Score: llm.Cosine(vec, c.Vector)})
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
	return out, nil
}
