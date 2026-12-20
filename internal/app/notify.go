package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/notify"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// workflowLink 是通知里「打开平台查看」的地址。
func (a *App) workflowLink() string {
	if a.Cfg.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(a.Cfg.PublicURL, "/") + "/#/workflows"
}

func triggerText(t string) string {
	switch {
	case t == "schedule":
		return "定时"
	case t == "webhook" || strings.HasPrefix(t, "webhook"):
		return "Webhook"
	case strings.HasPrefix(t, "event:"):
		rest := strings.TrimPrefix(t, "event:")
		if i := strings.IndexByte(rest, ':'); i > 0 {
			rest = rest[:i]
		}
		return "工具联动（" + rest + "）"
	case strings.HasPrefix(t, "agent:"):
		return "智能体触发（" + strings.TrimPrefix(t, "agent:") + "）"
	case t == "agent":
		return "智能体触发"
	case strings.HasPrefix(t, "manual:"):
		return "手动（" + strings.TrimPrefix(t, "manual:") + "）"
	case t == "manual":
		return "手动"
	}
	return t
}

// workflowMessage 把工作流事件写成一条通知。
func (a *App) workflowMessage(event string, run workflow.Run, d workflow.Definition) notify.Message {
	name := firstNonEmptyStr(d.Name, run.Workflow)
	m := notify.Message{Link: a.workflowLink(), Workflow: run.Workflow, RunID: run.ID}
	foot := fmt.Sprintf("\n\n> %s触发 · 运行 %s", triggerText(run.Trigger), run.ID)
	switch event {
	case notify.EventApproval:
		m.Title = "待审批：" + name
		m.Text = strings.TrimSpace(run.Approval) + "\n\n请到平台「工作流 → 运行记录」里同意或拒绝。" + foot
	case notify.EventFailed:
		m.Title = "运行失败：" + name
		m.Text = "失败原因：" + strings.TrimSpace(run.Error) + foot
	default:
		m.Title = "运行完成：" + name
		out := outputText(run.Output)
		if out == "" {
			out = fmt.Sprintf("已完成，共 %d 步。", len(run.Steps))
		}
		m.Text = out + foot
	}
	return m
}

func outputText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	default:
		b, _ := json.MarshalIndent(x, "", "  ")
		return "```\n" + string(b) + "\n```"
	}
}
