package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/settings"
)

// 向量模型的切换和兜底。
//
// 以前换向量模型要重启服务，而且保存时不检查：填了服务商没有的模型，重启后知识库检索全部报错。
// 现在：
//   - 保存前先用新模型向量化一句话，失败就不保存，直接告诉管理员原因；
//   - 保存成功后不用重启，各工作空间的知识库立即换到新模型对应的存储，并在后台按保存的原文重建索引；
//   - 启动时也先试一次，配置的模型用不了就临时退回本地哈希向量，保证检索可用，并在界面上醒目提示。

// ErrEmbedder 表示向量模型不可用。
var ErrEmbedder = errors.New("向量模型不可用")

// ReindexProgress 是换向量模型后后台重建索引的进度。
type ReindexProgress struct {
	Running    bool       `json:"running"`
	Embedder   string     `json:"embedder"`
	Workspaces int        `json:"workspaces"`
	Done       int        `json:"done"`
	Documents  int        `json:"documents"`
	Errors     []string   `json:"errors,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type embedState struct {
	mu       sync.Mutex
	fallback string // 启动时配置的向量模型不可用、临时退回哈希向量的原因；空表示正常
	reindex  *ReindexProgress
}

// CurrentEmbedder 返回正在使用的向量模型。
func (a *App) CurrentEmbedder() llm.Embedder {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Embedder
}

// EmbedFallback 返回启动时退回哈希向量的原因；正常时为空。
func (a *App) EmbedFallback() string {
	a.emb.mu.Lock()
	defer a.emb.mu.Unlock()
	return a.emb.fallback
}

// ReindexStatus 返回最近一次换模型后的重建进度；没有时为 nil。
func (a *App) ReindexStatus() *ReindexProgress {
	a.emb.mu.Lock()
	defer a.emb.mu.Unlock()
	if a.emb.reindex == nil {
		return nil
	}
	p := *a.emb.reindex
	p.Errors = append([]string(nil), p.Errors...)
	return &p
}

// unwrapOpenAIEmbedder 从可能的缓存包装里取出底层 OpenAI 客户端。
func unwrapOpenAIEmbedder(emb llm.Embedder) *llm.OpenAI {
	if c, ok := emb.(*llm.CachedEmbedder); ok {
		emb = c.Unwrap()
	}
	o, _ := emb.(*llm.OpenAI)
	return o
}

// ProbeEmbedder 用向量模型向量化一句话，检查能不能用、维度是否和填写的一致。
func ProbeEmbedder(ctx context.Context, emb llm.Embedder) error {
	o := unwrapOpenAIEmbedder(emb)
	if o == nil {
		return nil // 本地哈希向量不需要检查
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	old := o.MaxRetries
	o.MaxRetries = 0 // 检查时不重试，尽快给出结论
	defer func() { o.MaxRetries = old }()
	vecs, err := o.Embed(ctx, []string{"连接测试"})
	switch {
	case err != nil:
		return fmt.Errorf("%w：%s 调用失败：%v", ErrEmbedder, emb.Name(), err)
	case len(vecs) != 1:
		return fmt.Errorf("%w：%s 没有返回向量", ErrEmbedder, emb.Name())
	case len(vecs[0]) != emb.Dimension():
		return fmt.Errorf("%w：%s 返回的向量是 %d 维，和填写的 %d 维不一致", ErrEmbedder, emb.Name(), len(vecs[0]), emb.Dimension())
	}
	return nil
}

// startupEmbedder 在启动时选定向量模型：配置的模型用不了就退回哈希向量。
func (a *App) startupEmbedder(ctx context.Context, m settings.Model) llm.Embedder {
	emb := BuildEmbedder(m)
	if err := ProbeEmbedder(ctx, emb); err != nil {
		msg := fmt.Sprintf("%v。已临时改用本地哈希向量（local-hash），知识库检索可以用但效果较差。请到“平台管理 → 模型”改成可用的向量模型，保存后自动生效，不用重启。", err)
		slog.Error("向量模型不可用，已退回本地哈希向量", "embedder", emb.Name(), "err", err)
		a.emb.fallback = msg
		return llm.NewHashEmbedder(512)
	}
	return emb
}

func sameEmbedder(x, y llm.Embedder) bool {
	return x.Name() == y.Name() && x.Dimension() == y.Dimension()
}

// SwitchEmbedder 把所有工作空间的知识库换到新的向量模型，并在后台按保存的原文重建索引。
// emb 应该已经用 ProbeEmbedder 检查过。和正在用的相同时什么也不做。
func (a *App) SwitchEmbedder(ctx context.Context, emb llm.Embedder) error {
	a.mu.Lock()
	if sameEmbedder(a.Embedder, emb) {
		a.mu.Unlock()
		a.emb.mu.Lock()
		a.emb.fallback = ""
		a.emb.mu.Unlock()
		return nil
	}
	pg := a.pg
	if pg != nil && a.Embedder.Dimension() != emb.Dimension() {
		// pgvector 的表按维度区分，换维度要打开新维度的表
		np, err := rag.OpenPGStore(ctx, a.Cfg.DatabaseURL, emb.Dimension())
		if err != nil {
			a.mu.Unlock()
			return err
		}
		a.closers = append(a.closers, np.Close)
		pg = np
	}
	type job struct {
		ws string
		kb *rag.KB
	}
	var jobs []job
	for ws, rt := range a.runtimes {
		var st rag.Store
		if pg != nil {
			st = pg.Scope(ws)
		} else {
			rt.kbFile = filepath.Join(a.Cfg.DataDir, "workspaces", sanitize(ws), "kb-"+sanitize(emb.Name())+".json")
			mem, err := rag.NewMemoryStore(rt.kbFile)
			if err != nil {
				a.mu.Unlock()
				return err
			}
			st = mem
		}
		if err := rt.KB.Rebind(ctx, st, emb); err != nil {
			a.mu.Unlock()
			return fmt.Errorf("工作空间 %s 切换向量模型失败: %w", ws, err)
		}
		rt.kbStore = st
		jobs = append(jobs, job{ws, rt.KB})
	}
	a.pg, a.Embedder = pg, emb
	a.mu.Unlock()
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].ws < jobs[j].ws })

	p := &ReindexProgress{Running: true, Embedder: emb.Name(), Workspaces: len(jobs), StartedAt: time.Now().UTC()}
	a.emb.mu.Lock()
	a.emb.fallback = ""
	a.emb.reindex = p
	a.emb.mu.Unlock()
	slog.Info("已切换向量模型，开始在后台重建知识库索引", "embedder", emb.Name(), "workspaces", len(jobs))

	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
		defer cancel()
		for _, j := range jobs {
			res, err := j.kb.Reindex(bg)
			a.emb.mu.Lock()
			p.Done++
			p.Documents += len(res.Rebuilt)
			if err != nil {
				p.Errors = append(p.Errors, fmt.Sprintf("工作空间 %s：%v", j.ws, err))
			}
			if len(res.Missing) > 0 {
				p.Errors = append(p.Errors, fmt.Sprintf("工作空间 %s：%d 篇文档没有保存原文，需要重新上传", j.ws, len(res.Missing)))
			}
			a.emb.mu.Unlock()
		}
		now := time.Now().UTC()
		a.emb.mu.Lock()
		p.Running, p.FinishedAt = false, &now
		a.emb.mu.Unlock()
		slog.Info("知识库索引重建完成", "embedder", emb.Name(), "documents", p.Documents, "errors", len(p.Errors))
	}()
	return nil
}
