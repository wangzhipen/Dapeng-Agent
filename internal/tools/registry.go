// Package tools 是智能体可调用的工具：内置工具、知识库检索，以及通过配置声明的业务系统连接器
// （HTTP 接口、只读 SQL、Server-Planel 面板 API）。
//
// 每个工具有风险等级（沿用 Server-Planel AI 助手的 L1/L2/L3 分级思路）：
//   - read：只读，自动执行；
//   - write：会修改业务数据，必须由用户在界面上确认后才执行；
//   - danger：高风险，同样需要确认；建议只在工作流里配合审批节点使用。
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// Risk 是工具的风险等级。
type Risk string

const (
	RiskRead   Risk = "read"
	RiskWrite  Risk = "write"
	RiskDanger Risk = "danger"
)

// NeedsConfirm 表示执行前需要人工确认。
func (r Risk) NeedsConfirm() bool { return r == RiskWrite || r == RiskDanger }

// Tool 是一个可调用的工具。
type Tool struct {
	Spec      llm.ToolSpec
	Risk      Risk
	Connector string // 所属连接器，例如 builtin、biz、panel、sql
	Run       func(ctx context.Context, args map[string]any) (any, error)
	// Dedupe 不为空时，请用户确认前先查有没有相似的已有记录（例如重复的工单）。
	Dedupe *DedupeSpec
}

// Info 是工具的公开描述（给前端展示）。
type Info struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Risk        Risk           `json:"risk"`
	Connector   string         `json:"connector"`
	Parameters  map[string]any `json:"parameters"`
}

// Registry 保存全部工具。
type Registry struct {
	mu     sync.RWMutex
	tools  map[string]*Tool
	shared *Registry // 共用的连接器工具，可以整体替换（管理员修改连接器后不用重启）
}

func NewRegistry() *Registry { return &Registry{tools: map[string]*Tool{}} }

// Register 注册工具，重名报错。
func (r *Registry) Register(t *Tool) error {
	if t == nil || t.Spec.Name == "" || t.Run == nil {
		return errors.New("工具定义不完整")
	}
	if t.Risk == "" {
		t.Risk = RiskRead
	}
	if t.Spec.Parameters == nil {
		t.Spec.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.tools[t.Spec.Name]; dup {
		return fmt.Errorf("工具 %s 重复注册", t.Spec.Name)
	}
	r.tools[t.Spec.Name] = t
	return nil
}

// SetShared 设置共用的工具集（各工作空间共用的业务系统连接器）。本注册表里的同名工具优先。
func (r *Registry) SetShared(o *Registry) {
	r.mu.Lock()
	r.shared = o
	r.mu.Unlock()
}

// all 返回本注册表和共用工具集合并后的工具。
func (r *Registry) all() map[string]*Tool {
	r.mu.RLock()
	shared := r.shared
	out := make(map[string]*Tool, len(r.tools))
	for n, t := range r.tools {
		out[n] = t
	}
	r.mu.RUnlock()
	if shared != nil && shared != r {
		for n, t := range shared.all() {
			if _, dup := out[n]; !dup {
				out[n] = t
			}
		}
	}
	return out
}

// Get 返回工具。
func (r *Registry) Get(name string) (*Tool, bool) {
	r.mu.RLock()
	t, ok := r.tools[name]
	shared := r.shared
	r.mu.RUnlock()
	if !ok && shared != nil && shared != r {
		return shared.Get(name)
	}
	return t, ok
}

// Specs 返回给模型的工具定义；allow 非空时只返回其中的工具（按智能体配置裁剪工具集，减少误调用）。
func (r *Registry) Specs(allow []string) []llm.ToolSpec {
	tools := r.all()
	var names []string
	if len(allow) == 0 {
		for n := range tools {
			names = append(names, n)
		}
	} else {
		for _, n := range allow {
			if _, ok := tools[n]; ok {
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	out := make([]llm.ToolSpec, 0, len(names))
	for _, n := range names {
		out = append(out, tools[n].Spec)
	}
	return out
}

// List 返回全部工具的描述。
func (r *Registry) List() []Info {
	tools := r.all()
	out := make([]Info, 0, len(tools))
	for _, t := range tools {
		out = append(out, Info{Name: t.Spec.Name, Description: t.Spec.Description, Risk: t.Risk, Connector: t.Connector, Parameters: t.Spec.Parameters})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ParseArgs 解析模型给出的 JSON 参数，并按 schema 检查必填项与类型。
func ParseArgs(t *Tool, raw string) (map[string]any, error) {
	args := map[string]any{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			return nil, fmt.Errorf("参数不是合法 JSON: %w", err)
		}
	}
	props, _ := t.Spec.Parameters["properties"].(map[string]any)
	for _, req := range requiredList(t.Spec.Parameters["required"]) {
		v, ok := args[req]
		if !ok || v == nil || v == "" {
			return nil, fmt.Errorf("缺少必填参数 %s", req)
		}
	}
	for name, v := range args {
		p, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		if !typeOK(p["type"], v) {
			return nil, fmt.Errorf("参数 %s 类型应为 %v", name, p["type"])
		}
		if enum, ok := p["enum"].([]any); ok && !inEnum(enum, v) {
			return nil, fmt.Errorf("参数 %s 取值不在允许范围 %v 内", name, enum)
		}
	}
	return args, nil
}

func requiredList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, s := range x {
			if str, ok := s.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

func typeOK(t any, v any) bool {
	switch t {
	case "string":
		_, ok := v.(string)
		return ok
	case "integer", "number":
		_, ok := v.(float64)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return true
}

func inEnum(enum []any, v any) bool {
	for _, e := range enum {
		if fmt.Sprint(e) == fmt.Sprint(v) {
			return true
		}
	}
	return false
}

// Schema 是构造 JSON Schema 的小帮手。
func Schema(required []string, props map[string]map[string]any) map[string]any {
	p := map[string]any{}
	for k, v := range props {
		p[k] = v
	}
	s := map[string]any{"type": "object", "properties": p}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}
