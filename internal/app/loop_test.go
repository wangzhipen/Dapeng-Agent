package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

func TestBusinessLoopTicketCreateTriggersTriage(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	// 1. 普通工单：对话创建工单 → 人工确认 → 自动触发 ticket-triage → 自动检索+定级+分派给刘洋
	run, err := a.Agent.Chat(ctx, agent.Input{Agent: "helpdesk", Question: "帮我创建工单：VPN 登录认证失败，连不上公司内网"}, nil)
	if err != nil || run.Status != "waiting_confirm" {
		t.Fatalf("创建工单应等待确认：status=%s err=%v", run.Status, err)
	}
	var triggeredID string
	resumed, err := a.Agent.Confirm(ctx, run.ID, true, func(e agent.Event) {
		if e.Type == "tool_result" {
			if m, ok := e.Data.(map[string]any); ok {
				if tws, ok := m["triggeredWorkflows"].([]map[string]any); ok && len(tws) > 0 {
					triggeredID, _ = tws[0]["runId"].(string)
				}
			}
		}
	})
	if err != nil || resumed.Status != "done" {
		t.Fatalf("确认创建工单应完成：status=%s err=%v", resumed.Status, err)
	}
	if triggeredID == "" {
		t.Fatal("确认创建工单后应通过 tool_result 事件返回自动联动的 ticket-triage 运行 ID")
	}
	if !strings.Contains(resumed.Answer, "工单智能分派") {
		t.Fatalf("回答应向用户说明已联动工作流：%s", resumed.Answer)
	}
	// 等待后台自动联动的 ticket-triage 跑完
	var wfRun workflow.Run
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wfRun, _ = a.Workflows.Get(triggeredID)
		if wfRun.Status != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if wfRun.Status != "succeeded" || !strings.HasPrefix(wfRun.Trigger, "event:biz_ticket_create") {
		t.Fatalf("自动联动工作流应成功结束：%+v", wfRun)
	}
	tid := wfRun.Inputs["ticket_id"]
	tk, ok := a.Biz.Ticket(tid)
	if !ok || tk.Assignee != "刘洋" || tk.Status != "processing" {
		t.Fatalf("新建工单 %s 应被自动分派给刘洋并置为 processing：%+v", tid, tk)
	}

	// 2. 高优先级工单：对话创建并确认后，自动触发 ticket-triage 并在高优先级审批节点暂停
	run2, err := a.Agent.Chat(ctx, agent.Input{Agent: "helpdesk", Question: "帮我创建工单：生产环境全部宕机无法登录"}, nil)
	if err != nil || run2.Status != "waiting_confirm" {
		t.Fatalf("高危工单创建应等待确认：%v %+v", err, run2)
	}
	var highWfID string
	_, err = a.Agent.Confirm(ctx, run2.ID, true, func(e agent.Event) {
		if e.Type == "tool_result" {
			if m, ok := e.Data.(map[string]any); ok {
				if tws, ok := m["triggeredWorkflows"].([]map[string]any); ok && len(tws) > 0 {
					highWfID, _ = tws[0]["runId"].(string)
				}
			}
		}
	})
	if err != nil || highWfID == "" {
		t.Fatalf("高优先级工单也应自动联动工作流：err=%v id=%q", err, highWfID)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wfRun, _ = a.Workflows.Get(highWfID)
		if wfRun.Status != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if wfRun.Status != "waiting_approval" {
		t.Fatalf("高优先级工单联动工作流应停在人工审批节点，实际 %s", wfRun.Status)
	}
}

func TestWorkflowToolsRetrieveTopicsAndCycleGuard(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	// 1. 验证工作流工具注册与权限分级
	listTool, ok := a.Tools.Get("workflow_list")
	if !ok || listTool.Risk.NeedsConfirm() {
		t.Fatalf("workflow_list 应为只读工具：%+v", listTool)
	}
	runTool, ok := a.Tools.Get("workflow_run")
	if !ok || !runTool.Risk.NeedsConfirm() {
		t.Fatalf("workflow_run 应为需确认写工具：%+v", runTool)
	}
	statusTool, ok := a.Tools.Get("workflow_status")
	if !ok || statusTool.Risk.NeedsConfirm() {
		t.Fatalf("workflow_status 应为只读工具：%+v", statusTool)
	}

	out, err := listTool.Run(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if m := out.(map[string]any); m["total"].(int) < 3 {
		t.Fatalf("应列出内置工作流：%+v", out)
	}

	// 通过 workflow_run 执行 ticket-triage 并用 workflow_status 查询
	runOut, err := runTool.Run(ctx, map[string]any{"workflow_id": "ticket-triage", "inputs": map[string]any{"ticket_id": "T-1001"}})
	if err != nil {
		t.Fatal(err)
	}
	runID, _ := runOut.(map[string]any)["runId"].(string)
	if runID == "" {
		t.Fatalf("workflow_run 应返回 runId：%+v", runOut)
	}
	stOut, err := statusTool.Run(ctx, map[string]any{"run_id": runID})
	if err != nil || stOut.(map[string]any)["workflow"] != "ticket-triage" {
		t.Fatalf("workflow_status 应返回运行详情：%v %+v", err, stOut)
	}

	// 2. 验证工作流 retrieve 节点的 topics 知识分类过滤
	def := workflow.Definition{
		ID:   "ops-only-kb",
		Name: "仅运维知识检索",
		Steps: []workflow.Step{{
			ID:     "kb",
			Type:   "retrieve",
			Query:  "上海住宿费报销标准",
			TopK:   3,
			Topics: []string{"ops"},
		}},
		Output: "{{steps.kb.text}}",
	}
	tr, err := a.Workflows.TestRun(ctx, def, nil, "test")
	if err != nil || tr.Status != "succeeded" {
		t.Fatalf("TestRun 失败：%v %+v", err, tr)
	}
	if strings.Contains(tr.Output.(string), "finance/expense-policy.md") {
		t.Fatalf("限定 topics=[ops] 时不应召回 finance 文档：%v", tr.Output)
	}

	// 3. 验证防环：工作流内再触发自身对应的 OnTool 时不会死循环
	selfDef := workflow.Definition{
		ID:           "self-loop-guard",
		Name:         "自触发防环测试",
		OnTool:       "current_time",
		OnToolInputs: map[string]string{},
		Steps:        []workflow.Step{{ID: "t", Type: "tool", Tool: "current_time"}},
	}
	if _, err := a.Workflows.Save(ctx, selfDef, "test", 0, true); err != nil {
		t.Fatal(err)
	}
	rSelf, err := a.Workflows.Start(ctx, "self-loop-guard", nil, "test")
	if err != nil || rSelf.Status != "succeeded" {
		t.Fatalf("自触发工作流运行应安全结束：%v %+v", err, rSelf)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(a.Workflows.RunsOf("self-loop-guard", 20)); n != 1 {
		t.Fatalf("防环机制应阻止重复自触发，期望 1 次运行，实际 %d 次", n)
	}
}
