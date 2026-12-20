package eval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 实验类型。
const (
	KindPrompt    = "prompt"    // 提示词版本对比
	KindRetrieval = "retrieval" // 检索方式对比
	KindChunking  = "chunking"  // 切分策略对比
)

// Experiment 是一次保存下来的调优实验：用了什么评测集、什么模型、对比了哪些版本或配置、结果如何。
// 每次在界面或命令行里跑评测都会留一条，方便回看“为什么当时选了这个版本”。
type Experiment struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"createdAt"`
	Actor     string    `json:"actor"`
	Set       string    `json:"set"`
	Model     string    `json:"model"`
	Embedder  string    `json:"embedder,omitempty"`
	Prompt    string    `json:"prompt,omitempty"` // 提示词 ID
	Note      string    `json:"note,omitempty"`
	// Labels 是参与对比的版本或配置名称。
	Labels []string `json:"labels"`
	// Best 是本次表现最好的一项及其主要指标。
	Best      string            `json:"best,omitempty"`
	BestValue float64           `json:"bestValue"`
	Metric    string            `json:"metric,omitempty"`
	Prompts   []Summary         `json:"prompts,omitempty"`
	Retrieval []RetrievalResult `json:"retrieval,omitempty"`
	Chunking  []ChunkingResult  `json:"chunking,omitempty"`
	Markdown  string            `json:"markdown,omitempty"`
}

// Brief 是列表里展示的摘要（不含逐条结果）。
func (e Experiment) Brief() Experiment {
	b := e
	b.Prompts, b.Retrieval, b.Chunking, b.Markdown = nil, nil, nil, ""
	return b
}

// NewExperiment 根据结果补全 ID、时间和最佳项。
func NewExperiment(kind, set, actor, model, note string) Experiment {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return Experiment{ID: "exp_" + hex.EncodeToString(b[:]), Kind: kind, CreatedAt: time.Now().UTC(), Actor: actor, Set: set, Model: model, Note: note, Labels: []string{}}
}

// Finish 根据结果算出最佳项。
func (e *Experiment) Finish() {
	pick := func(label string, v float64) {
		if e.Best == "" || v > e.BestValue {
			e.Best, e.BestValue = label, v
		}
	}
	switch e.Kind {
	case KindPrompt:
		e.Metric = "平均得分"
		for _, s := range e.Prompts {
			e.Labels = append(e.Labels, s.PromptVersion)
			pick(s.PromptVersion, s.AvgScore)
		}
		e.Markdown = Compare(e.Prompts)
	case KindRetrieval:
		e.Metric = "MRR"
		for _, r := range e.Retrieval {
			e.Labels = append(e.Labels, r.Label)
			pick(r.Label, r.MRR)
		}
	case KindChunking:
		e.Metric = "MRR"
		for _, r := range e.Chunking {
			e.Labels = append(e.Labels, r.Label)
			pick(r.Label, r.MRR)
		}
	}
}

// History 保存实验记录，每个工作空间最多保留 keep 条。
type History struct {
	Col  *store.Collection
	Keep int
}

// Save 保存一条实验记录。
func (h History) Save(ctx context.Context, e Experiment) error {
	if h.Col == nil {
		return nil
	}
	if err := h.Col.Put(ctx, e.ID, e); err != nil {
		return err
	}
	if h.Keep <= 0 {
		return nil
	}
	if t, ok := h.Col.S.(interface {
		Trim(context.Context, string, string, int) error
	}); ok {
		return t.Trim(ctx, h.Col.Kind, h.Col.WS, h.Keep)
	}
	return nil
}

// List 返回最近的实验摘要。
func (h History) List(ctx context.Context, limit int) ([]Experiment, error) {
	all, err := store.Load[Experiment](ctx, h.Col, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Experiment, 0, len(all))
	for _, e := range all {
		out = append(out, e.Brief())
	}
	return out, nil
}

// Get 返回一条完整的实验记录。
func (h History) Get(ctx context.Context, id string) (Experiment, error) {
	var e Experiment
	err := h.Col.Get(ctx, id, &e)
	return e, err
}

// Delete 删除一条实验记录。
func (h History) Delete(ctx context.Context, id string) error {
	if _, err := h.Get(ctx, id); err != nil {
		return err
	}
	return h.Col.Delete(ctx, id)
}
