package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// DedupeSpec 让写操作在请用户确认前先查重，例如建工单前查有没有相同的未关闭工单。
// 在 connectors.yaml 的接口下声明：
//
//	dedupe:
//	  tool: biz_ticket_list        # 用来查已有记录的只读接口
//	  args: {status: open}         # 调用它的参数
//	  list: tickets                # 结果里列表所在的字段；为空表示结果本身就是列表
//	  fields: [title, description] # 参与比较的字段（新记录取参数里的同名字段）
//	  id: id                       # 记录编号字段
//	  title: title                 # 展示用的标题字段
type DedupeSpec struct {
	Tool   string         `yaml:"tool" json:"tool"`
	Args   map[string]any `yaml:"args" json:"args,omitempty"`
	List   string         `yaml:"list" json:"list,omitempty"`
	Fields []string       `yaml:"fields" json:"fields"`
	ID     string         `yaml:"id" json:"id,omitempty"`
	Title  string         `yaml:"title" json:"title,omitempty"`
	// MinScore 是判定相似的最低分（0~1），默认 0.3。
	MinScore float64 `yaml:"min_score" json:"minScore,omitempty"`
}

// Similar 是一条疑似重复的已有记录。
type Similar struct {
	ID     string         `json:"id"`
	Title  string         `json:"title"`
	Score  float64        `json:"score"`
	Fields map[string]any `json:"fields,omitempty"`
}

// FindSimilar 按 t.Dedupe 查出和这次参数相似的已有记录，最多 3 条，按相似度从高到低。
// 用来查重的接口必须是只读的。t 没有声明 Dedupe 时返回 nil。
func FindSimilar(ctx context.Context, reg *Registry, t *Tool, args map[string]any) ([]Similar, error) {
	d := t.Dedupe
	if d == nil || len(d.Fields) == 0 {
		return nil, nil
	}
	lister, ok := reg.Get(d.Tool)
	if !ok {
		return nil, fmt.Errorf("查重接口 %s 不存在", d.Tool)
	}
	if lister.Risk != RiskRead {
		return nil, fmt.Errorf("查重接口 %s 不是只读接口", d.Tool)
	}
	qArgs := map[string]any{}
	for k, v := range d.Args {
		qArgs[k] = v
	}
	out, err := lister.Run(ctx, qArgs)
	if err != nil {
		return nil, err
	}
	items := listOf(out, d.List)
	query := joinFields(args, d.Fields)
	min := d.MinScore
	if min <= 0 {
		min = 0.3
	}
	idKey, titleKey := d.ID, d.Title
	if idKey == "" {
		idKey = "id"
	}
	if titleKey == "" {
		titleKey = d.Fields[0]
	}
	var res []Similar
	for _, it := range items {
		score := Similarity(query, joinFields(it, d.Fields))
		// 标题单独比一次：标题几乎一样、描述写法不同的也算重复；任一方缺失字段时不比较，避免 <nil> 假阳性
		a0, okA := nonEmptyStr(args[d.Fields[0]])
		b0, okB := nonEmptyStr(it[d.Fields[0]])
		if okA && okB {
			if ts := Similarity(a0, b0); ts*0.9 > score {
				score = ts * 0.9
			}
		}
		if score < min {
			continue
		}
		fields := map[string]any{}
		for _, k := range []string{"status", "priority", "assignee", "reporter", "createdAt"} {
			if v, ok := it[k]; ok && v != nil && v != "" {
				fields[k] = v
			}
		}
		idVal, _ := nonEmptyStr(it[idKey])
		titleVal, _ := nonEmptyStr(it[titleKey])
		res = append(res, Similar{ID: idVal, Title: titleVal, Score: float64(int(score*100+0.5)) / 100, Fields: fields})
	}
	sort.SliceStable(res, func(i, j int) bool { return res[i].Score > res[j].Score })
	if len(res) > 3 {
		res = res[:3]
	}
	return res, nil
}

// Similarity 是两段文本的相似度（0~1）：按中文二元词、英文单词算 Jaccard 系数，单字不参与。
func Similarity(a, b string) float64 {
	sa, sb := termSet(a), termSet(b)
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	inter := 0
	for t := range sa {
		if sb[t] {
			inter++
		}
	}
	return float64(inter) / float64(len(sa)+len(sb)-inter)
}

func termSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range textutil.Tokens(s) {
		// 单个汉字太常见，只用二元词和英文单词比较
		if r := []rune(t); len(r) == 1 && textutil.IsCJK(r[0]) {
			continue
		}
		m[t] = true
	}
	return m
}

func nonEmptyStr(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	return s, s != ""
}

func joinFields(m map[string]any, fields []string) string {
	var parts []string
	for _, f := range fields {
		if v, ok := m[f]; ok && v != nil {
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, "\n")
}

// listOf 从接口结果里取出记录列表。
func listOf(out any, key string) []map[string]any {
	var raw any = out
	if key != "" {
		m, ok := out.(map[string]any)
		if !ok {
			return nil
		}
		raw = m[key]
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var items []map[string]any
	for _, x := range arr {
		if m, ok := x.(map[string]any); ok {
			items = append(items, m)
		}
	}
	return items
}
