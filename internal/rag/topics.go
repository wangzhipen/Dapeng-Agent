package rag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 分类（topic）决定文档归哪些智能体检索：智能体配置了知识范围（agents.yaml 的 knowledge）时，
// 只检索分类在范围内的文档，服务台查不到运维手册，运维助手也不会引用报销制度。
//
// 一篇文档的分类 = 来源所在的目录（例如 ops/runbook-disk.md 属于 ops；页面上传的 upload/ 不算）
//                + 导入时的标签 + 管理员在知识库页面补充的分类。
// 补充的分类单独保存（和可见范围一样），重建索引、换向量模型都不影响。

const maxTopics = 10

// NormalizeTopics 整理分类：去空白、转小写、去重；只允许字母、数字、中文、- 和 _。
func NormalizeTopics(in []string) ([]string, error) {
	var out []string
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || slices.Contains(out, t) {
			continue
		}
		if len([]rune(t)) > 20 {
			return nil, fmt.Errorf("分类 %q 太长（最多 20 个字）", t)
		}
		for _, r := range t {
			if !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 0x4e00 && r <= 0x9fff) {
				return nil, fmt.Errorf("分类 %q 里有不支持的字符，只能用字母、数字、中文、- 和 _", t)
			}
		}
		out = append(out, t)
	}
	if len(out) > maxTopics {
		return nil, fmt.Errorf("一篇文档最多 %d 个分类", maxTopics)
	}
	return out, nil
}

// folderOf 返回来源的第一级目录（upload 不算分类）。
func folderOf(source string) string {
	s := strings.ReplaceAll(source, "\\", "/")
	i := strings.Index(s, "/")
	if i <= 0 {
		return ""
	}
	f := strings.ToLower(s[:i])
	if f == "upload" || strings.Contains(f, ":") { // URL（https:）不算目录
		return ""
	}
	return f
}

// TopicsOf 返回文档的全部分类（目录 + 标签 + 补充的分类）。
func (kb *KB) TopicsOf(d Document) []string {
	var out []string
	add := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	add(folderOf(d.Source))
	for _, t := range d.Tags {
		add(t)
	}
	kb.mu.RLock()
	extra := kb.topics[d.ID]
	kb.mu.RUnlock()
	for _, t := range extra {
		add(t)
	}
	return out
}

// ExtraTopics 返回管理员补充的分类。
func (kb *KB) ExtraTopics(docID string) []string {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return slices.Clone(kb.topics[docID])
}

// AttachTopics 让知识库把补充的分类保存在 col 里，并读出已保存的设置。
func (kb *KB) AttachTopics(ctx context.Context, col *store.Collection) error {
	kb.topicCol = col
	if col == nil {
		return nil
	}
	type rec struct {
		DocID  string   `json:"docId"`
		Topics []string `json:"topics"`
	}
	recs, err := store.Load[rec](ctx, col, 0)
	if err != nil {
		return err
	}
	m := map[string][]string{}
	for _, r := range recs {
		if r.DocID != "" && len(r.Topics) > 0 {
			m[r.DocID] = r.Topics
		}
	}
	kb.mu.Lock()
	kb.topics = m
	kb.mu.Unlock()
	return nil
}

// SetTopics 设置文档补充的分类；传空表示清掉补充的分类（目录和标签带来的分类不受影响）。
func (kb *KB) SetTopics(ctx context.Context, docID string, topics []string) ([]string, error) {
	if _, ok := kb.Doc(docID); !ok {
		return nil, ErrDocNotFound
	}
	topics, err := NormalizeTopics(topics)
	if err != nil {
		return nil, err
	}
	if kb.topicCol != nil {
		if len(topics) == 0 {
			if err := kb.topicCol.Delete(ctx, docID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		} else if err := kb.topicCol.Put(ctx, docID, struct {
			DocID  string   `json:"docId"`
			Topics []string `json:"topics"`
		}{docID, topics}); err != nil {
			return nil, err
		}
	}
	kb.mu.Lock()
	if kb.topics == nil {
		kb.topics = map[string][]string{}
	}
	if len(topics) == 0 {
		delete(kb.topics, docID)
	} else {
		kb.topics[docID] = topics
	}
	kb.mu.Unlock()
	return topics, nil
}

func (kb *KB) forgetTopics(ctx context.Context, docID string) {
	kb.mu.Lock()
	delete(kb.topics, docID)
	kb.mu.Unlock()
	if kb.topicCol != nil {
		_ = kb.topicCol.Delete(ctx, docID)
	}
}

type scopeKey struct{}

// WithScope 限定这次检索只查哪些分类的文档（智能体的知识范围）。为空不限定。
func WithScope(ctx context.Context, topics []string) context.Context {
	if len(topics) == 0 {
		return ctx
	}
	return context.WithValue(ctx, scopeKey{}, topics)
}

// ScopeFrom 取出检索范围。
func ScopeFrom(ctx context.Context) []string {
	s, _ := ctx.Value(scopeKey{}).([]string)
	return s
}

// scopeFunc 返回按检索范围过滤文档的函数；没有限定范围时返回 nil。
func (kb *KB) scopeFunc(ctx context.Context) func(docID string) bool {
	scope := ScopeFrom(ctx)
	if len(scope) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, s := range scope {
		want[strings.ToLower(strings.TrimSpace(s))] = true
	}
	kb.mu.RLock()
	docs := kb.docs
	kb.mu.RUnlock()
	ok := map[string]bool{}
	for id, d := range docs {
		for _, t := range kb.TopicsOf(d) {
			if want[t] {
				ok[id] = true
				break
			}
		}
	}
	return func(docID string) bool { return ok[docID] }
}
