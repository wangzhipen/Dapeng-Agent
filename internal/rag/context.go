package rag

import "strings"

// expandContext 按同文档、同章节的相邻块窗口（window=1/2）扩展命中的片段，
// 自动去掉块间重叠文本，避免条款/表格被切在两个块边界导致信息残缺。
// 同时如果多个命中块的扩展区间互相覆盖，自动跳过被完全包含的冗余命中。
func expandContext(hits []Hit, idx *bm25Index, window int) []Hit {
	if window <= 0 || idx == nil || len(hits) == 0 {
		return hits
	}
	if window > 2 {
		window = 2
	}
	type span struct {
		docID string
		lo    int
		hi    int
	}
	var covered []span
	out := make([]Hit, 0, len(hits))
	for _, h := range hits {
		docChunks := idx.byDoc[h.DocID]
		if len(docChunks) <= 1 {
			h.N = len(out) + 1
			out = append(out, h)
			continue
		}
		pos := -1
		for i, c := range docChunks {
			if c.ID == h.ChunkID {
				pos = i
				break
			}
		}
		if pos < 0 {
			h.N = len(out) + 1
			out = append(out, h)
			continue
		}
		lo := max(0, pos-window)
		hi := min(len(docChunks)-1, pos+window)
		// 只拼接同章节（相同 Heading）的相邻块，避免跨节引入不相关规定
		targetHeading := docChunks[pos].Heading
		for lo < pos && docChunks[lo].Heading != targetHeading {
			lo++
		}
		for hi > pos && docChunks[hi].Heading != targetHeading {
			hi--
		}
		// 若当前块已被前面更高排名的扩展窗口完全覆盖，跳过避免重复内容占用模型上下文
		redundant := false
		for _, sp := range covered {
			if sp.docID == h.DocID && pos >= sp.lo && pos <= sp.hi {
				redundant = true
				break
			}
		}
		if redundant {
			continue
		}
		covered = append(covered, span{docID: h.DocID, lo: lo, hi: hi})

		merged := docChunks[lo].Text
		for i := lo + 1; i <= hi; i++ {
			merged = mergeOverlap(merged, docChunks[i].Text)
		}
		h.Text = merged
		h.N = len(out) + 1
		out = append(out, h)
	}
	return out
}

// mergeOverlap 拼接相邻两块文本，并自动消除 a 尾部与 b 头部相同的重叠部分。
func mergeOverlap(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ra, rb := []rune(a), []rune(b)
	maxCheck := min(len(ra), len(rb), 240)
	for k := maxCheck; k >= 8; k-- {
		if string(ra[len(ra)-k:]) == string(rb[:k]) {
			return a + strings.TrimLeft(string(rb[k:]), "\n")
		}
	}
	return a + "\n" + b
}
