package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// registerWorkflowTools 把工作流能力作为工具注册到本空间的工具表，让智能体可以查看、触发（需人工确认）和查询工作流进度，
// 与「工具事件 → 自动触发工作流」一起形成完整的智能体 ↔ 工作流双向业务闭环。
func (a *App) registerWorkflowTools(rt *Runtime) error {
	if rt == nil || rt.Tools == nil || rt.Workflows == nil {
		return nil
	}
	list := []*tools.Tool{
		{
			Spec: llm.ToolSpec{
				Name:        "workflow_list",
				Description: "查看当前工作空间可用的自动化工作流列表（包含 ID、名称、所需入参、定时规则及自动联动工具）。",
				Parameters:  tools.Schema(nil, map[string]map[string]any{}),
			},
			Risk: tools.RiskRead, Connector: "workflow",
			Run: func(context.Context, map[string]any) (any, error) {
				defs := rt.Workflows.List()
				items := make([]map[string]any, 0, len(defs))
				for _, d := range defs {
					items = append(items, map[string]any{
						"id":          d.ID,
						"name":        d.Name,
						"description": d.Description,
						"inputs":      d.Inputs,
						"schedule":    d.Schedule,
						"onTool":      d.OnTool,
					})
				}
				return map[string]any{"workflows": items, "total": len(items)}, nil
			},
		},
		{
			Spec: llm.ToolSpec{
				Name:        "workflow_run",
				Description: "触发执行一个指定的工作流（如工单智能分派 ticket-triage、待付款订单跟进 order-followup、运维日报 daily-ops-report）。该操作会启动自动化流程，执行前需要用户确认。",
				Parameters: tools.Schema([]string{"workflow_id"}, map[string]map[string]any{
					"workflow_id": {"type": "string", "description": "工作流 ID，可先调用 workflow_list 查看"},
					"inputs":      {"type": "object", "description": "工作流入参键值对象，例如 {\"ticket_id\":\"T-1001\"}"},
				}),
			},
			Risk: tools.RiskWrite, Connector: "workflow",
			Run: func(ctx context.Context, args map[string]any) (any, error) {
				id := strings.TrimSpace(fmt.Sprint(args["workflow_id"]))
				if id == "" || id == "<nil>" {
					return nil, errors.New("缺少 workflow_id")
				}
				inputs := map[string]string{}
				if raw, ok := args["inputs"].(map[string]any); ok {
					for k, v := range raw {
						if v != nil {
							inputs[k] = fmt.Sprint(v)
						}
					}
				}
				trigger := "agent"
				if actor, ok := tools.ActorFrom(ctx); ok && actor.Email != "" {
					trigger = "agent:" + actor.Email
				}
				run, err := rt.Workflows.StartWith(ctx, id, inputs, trigger, true)
				if err != nil {
					return nil, err
				}
				// 短暂等待最多 8 秒：快速完成或到达审批节点时立刻返回完整状态，长流程则转入后台不阻塞对话
				deadline := time.Now().Add(8 * time.Second)
				for run.Status == "running" && time.Now().Before(deadline) {
					select {
					case <-ctx.Done():
						break
					case <-time.After(100 * time.Millisecond):
					}
					if cur, ok := rt.Workflows.Get(run.ID); ok {
						run = cur
					}
					if ctx.Err() != nil {
						break
					}
				}
				return summarizeWorkflowRun(run), nil
			},
		},
		{
			Spec: llm.ToolSpec{
				Name:        "workflow_status",
				Description: "查询某次工作流运行的最新进度、审批说明和输出结果；不传 run_id 时返回本空间最近 5 次运行记录。",
				Parameters: tools.Schema(nil, map[string]map[string]any{
					"run_id": {"type": "string", "description": "工作流运行 ID（如 wf_xxx），留空则列出最近 5 次运行"},
				}),
			},
			Risk: tools.RiskRead, Connector: "workflow",
			Run: func(_ context.Context, args map[string]any) (any, error) {
				id, _ := args["run_id"].(string)
				id = strings.TrimSpace(id)
				if id != "" {
					run, ok := rt.Workflows.Get(id)
					if !ok {
						return nil, fmt.Errorf("未找到工作流运行 %s", id)
					}
					return summarizeWorkflowRun(run), nil
				}
				runs := rt.Workflows.Runs(5)
				items := make([]map[string]any, 0, len(runs))
				for _, r := range runs {
					items = append(items, summarizeWorkflowRun(r))
				}
				return map[string]any{"runs": items, "total": len(items)}, nil
			},
		},
	}
	for _, t := range list {
		if err := rt.Tools.Register(t); err != nil {
			return err
		}
	}
	return nil
}

func summarizeWorkflowRun(r workflow.Run) map[string]any {
	steps := make([]map[string]any, 0, len(r.Steps))
	for _, s := range r.Steps {
		item := map[string]any{"id": s.ID, "name": s.Name, "type": s.Type, "status": s.Status}
		if s.Error != "" {
			item["error"] = s.Error
		}
		steps = append(steps, item)
	}
	out := map[string]any{
		"runId":    r.ID,
		"workflow": r.Workflow,
		"status":   r.Status,
		"trigger":  r.Trigger,
		"inputs":   r.Inputs,
		"steps":    steps,
	}
	if r.Approval != "" {
		out["approval"] = r.Approval
	}
	if r.Output != nil {
		out["output"] = r.Output
	}
	if r.Error != "" {
		out["error"] = r.Error
	}
	return out
}
