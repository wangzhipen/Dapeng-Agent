package llm

import (
	"context"
	"hash/fnv"
	"math"

	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// HashEmbedder 是不依赖任何模型服务的本地向量化器（特征哈希）。
// 它不懂语义，只能做“字面相近”的召回，用于离线演示和 CI；
// 生产环境请配置真正的 Embedding 模型（如 text-embedding-3-small、text-embedding-v3）。
type HashEmbedder struct{ Dim int }

func NewHashEmbedder(dim int) *HashEmbedder {
	if dim <= 0 {
		dim = 512
	}
	return &HashEmbedder{Dim: dim}
}

func (h *HashEmbedder) Name() string   { return "local-hash" }
func (h *HashEmbedder) Dimension() int { return h.Dim }

func (h *HashEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, h.Dim)
		for _, tok := range textutil.Tokens(t) {
			f := fnv.New64a()
			f.Write([]byte(tok))
			sum := f.Sum64()
			sign := float32(1)
			if sum&1 == 1 {
				sign = -1
			}
			weight := float32(1)
			if len([]rune(tok)) > 1 {
				weight = 1.5 // 二元词组与英文单词更有区分度
			}
			v[int((sum>>1)%uint64(h.Dim))] += sign * weight
		}
		out[i] = normalize(v)
	}
	return out, nil
}

func normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	n := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= n
	}
	return v
}

// Cosine 计算两个已归一化向量的余弦相似度。
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}
