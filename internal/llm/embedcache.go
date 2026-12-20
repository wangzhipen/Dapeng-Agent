package llm

import (
	"container/list"
	"context"
	"sync"
)

// CachedEmbedder 为底层 Embedder 增加线程安全的 LRU 向量缓存，
// 并对单次批量请求内部的重复文本去重，显著降低重复检索、追问和评测时的 API 延迟与费用。
type CachedEmbedder struct {
	inner Embedder
	cap   int

	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List
}

type embedCacheEntry struct {
	key string
	vec []float32
}

// NewCachedEmbedder 用 LRU 缓存包装一个 Embedder；capacity <= 0 时默认 2048。
func NewCachedEmbedder(inner Embedder, capacity int) *CachedEmbedder {
	if capacity <= 0 {
		capacity = 2048
	}
	return &CachedEmbedder{
		inner: inner,
		cap:   capacity,
		items: make(map[string]*list.Element, min(capacity, 256)),
		order: list.New(),
	}
}

// Unwrap 返回被包装的底层 Embedder，便于 Probe/Test 等修改重试次数。
func (c *CachedEmbedder) Unwrap() Embedder { return c.inner }

func (c *CachedEmbedder) Dimension() int { return c.inner.Dimension() }
func (c *CachedEmbedder) Name() string   { return c.inner.Name() }

func (c *CachedEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, len(texts))
	missIdx := map[string][]int{}
	var missTexts []string

	c.mu.Lock()
	for i, t := range texts {
		if el, ok := c.items[t]; ok {
			c.order.MoveToFront(el)
			out[i] = el.Value.(*embedCacheEntry).vec
			continue
		}
		if _, seen := missIdx[t]; !seen {
			missTexts = append(missTexts, t)
		}
		missIdx[t] = append(missIdx[t], i)
	}
	c.mu.Unlock()

	if len(missTexts) == 0 {
		return out, nil
	}
	vecs, err := c.inner.Embed(ctx, missTexts)
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(missTexts) {
		return vecs, nil
	}

	c.mu.Lock()
	for i, t := range missTexts {
		v := vecs[i]
		for _, pos := range missIdx[t] {
			out[pos] = v
		}
		if el, ok := c.items[t]; ok {
			el.Value.(*embedCacheEntry).vec = v
			c.order.MoveToFront(el)
		} else {
			el := c.order.PushFront(&embedCacheEntry{key: t, vec: v})
			c.items[t] = el
			if c.order.Len() > c.cap {
				back := c.order.Back()
				if back != nil {
					c.order.Remove(back)
					delete(c.items, back.Value.(*embedCacheEntry).key)
				}
			}
		}
	}
	c.mu.Unlock()
	return out, nil
}
