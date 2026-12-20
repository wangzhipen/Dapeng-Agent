package workflow

import (
	"context"
	"log/slog"
	"strings"
)

// TriggeredRun 是由工具事件自动联动启动的工作流概要，供对话界面和智能体展示闭环状态。
type TriggeredRun struct {
	RunID        string `json:"runId"`
	Workflow     string `json:"workflow"`
	WorkflowName string `json:"workflowName"`
	Status       string `json:"status"`
}

type eventChainKey struct{}

type eventChain struct {
	ancestors map[string]bool
	depth     int
}

const maxEventCascadeDepth = 2

func withEventChain(ctx context.Context, workflowID string) context.Context {
	prev, _ := ctx.Value(eventChainKey{}).(eventChain)
	next := eventChain{ancestors: make(map[string]bool, len(prev.ancestors)+1), depth: prev.depth + 1}
	for k, v := range prev.ancestors {
		next.ancestors[k] = v
	}
	if workflowID != "" {
		next.ancestors[workflowID] = true
	}
	return context.WithValue(ctx, eventChainKey{}, next)
}

func canTriggerEvent(ctx context.Context, workflowID string) bool {
	c, ok := ctx.Value(eventChainKey{}).(eventChain)
	if !ok {
		return true
	}
	if c.depth >= maxEventCascadeDepth || c.ancestors[workflowID] {
		return false
	}
	return true
}

// TriggerByTool 在工具成功执行后，自动查找订阅了该工具（OnTool == toolName）的工作流并在后台异步触发。
// 内置级联深度与祖先集合防环保护，不会出现工作流互相死循环触发。
func (e *Engine) TriggerByTool(ctx context.Context, toolName string, args map[string]any, result any, source string) []TriggeredRun {
	if e == nil || strings.TrimSpace(toolName) == "" {
		return nil
	}
	if e.closed.Load() {
		return nil
	}
	defs := e.List()
	var matched []Definition
	for _, d := range defs {
		if strings.TrimSpace(d.OnTool) == toolName {
			matched = append(matched, d)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	// 构造临时 Run 仅用于复用 {{tool.result.id}} / {{tool.args.title}} 模板渲染
	scopeRun := &Run{
		Inputs: map[string]string{},
		scope: map[string]any{
			"tool": map[string]any{
				"name":   toolName,
				"args":   normalizeJSON(args),
				"result": normalizeJSON(result),
			},
			"source": source,
		},
	}
	var out []TriggeredRun
	for _, d := range matched {
		if !canTriggerEvent(ctx, d.ID) {
			slog.Warn("跳过工作流事件联动以防止循环触发", "workflow", d.ID, "tool", toolName, "source", source)
			continue
		}
		inputs := map[string]string{}
		for k, tpl := range d.OnToolInputs {
			inputs[k] = strings.TrimSpace(asString(e.resolve(tpl, scopeRun)))
		}
		triggerBy := "event:" + toolName
		if source != "" {
			triggerBy = "event:" + toolName + ":" + source
		}
		r, err := e.StartWith(withEventChain(ctx, d.ID), d.ID, inputs, triggerBy, true)
		if err != nil {
			slog.Warn("工具联动启动工作流失败", "workflow", d.ID, "tool", toolName, "err", err)
			continue
		}
		out = append(out, TriggeredRun{
			RunID:        r.ID,
			Workflow:     d.ID,
			WorkflowName: firstNonEmpty(d.Name, d.ID),
			Status:       r.Status,
		})
	}
	return out
}

// Close 取消并等待引擎内所有后台异步工作流退出（用于优雅停机与测试清理）。
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.closed.Store(true)
	if e.bgCancel != nil {
		e.bgCancel()
	}
	e.bgWG.Wait()
}
