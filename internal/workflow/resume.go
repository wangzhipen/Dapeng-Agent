package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// ResumeResult 是一次续跑的统计。
type ResumeResult struct {
	Resumed int // 从中断的步骤继续执行
	Gated   int // 中断在写操作上，改为等人确认
	Failed  int // 无法续跑，标记为失败
}

// maxResumes 防止某个步骤每次执行都让服务崩溃时陷入「重启 → 续跑 → 崩溃」的循环。
const maxResumes = 3

// ResumeInterrupted 续跑上次服务退出时还在运行的流程。只应在服务启动完成后调用一次。
//
// 运行状态在每一步完成后都会保存，所以能从中断的那一步重新开始：
//   - 只读步骤（大模型、检索、代码、条件等）直接重新执行；
//   - 写操作（会改业务数据的工具、POST/PUT/DELETE 请求）可能已经执行了一半，重新执行可能重复写入，
//     所以改成「等待审批」，由人确认业务系统里没有生效后再同意重新执行；
//   - 循环里包含写操作时无法判断执行到第几项，标记为失败，请人工检查后重新运行。
func (e *Engine) ResumeInterrupted(ctx context.Context) ResumeResult {
	e.mu.Lock()
	var pending []*Run
	for _, r := range e.runs {
		if r.Status == "running" {
			pending = append(pending, copyRun(r))
		}
	}
	e.mu.Unlock()
	sort.Slice(pending, func(i, j int) bool { return pending[i].CreatedAt.Before(pending[j].CreatedAt) })

	var res ResumeResult
	for _, run := range pending {
		run.rebuildOutputs()
		run.Partial = ""
		d, ok := e.defFor(run)
		fail := func(msg string) {
			e.finish(run, "failed", msg)
			e.publish(run)
			res.Failed++
			slog.Warn("中断的工作流运行无法续跑", "run", run.ID, "workflow", run.Workflow, "reason", msg)
		}
		switch {
		case !ok:
			fail("服务重启时运行被中断，流程已经删除，无法续跑")
			continue
		case !run.Test && run.Version != 0 && d.Version != run.Version:
			fail(fmt.Sprintf("服务重启时运行被中断；流程已经从版本 %d 改成 %d，为避免按新流程接着跑旧运行，没有续跑，请重新运行", run.Version, d.Version))
			continue
		case run.Resumed >= maxResumes:
			fail(fmt.Sprintf("服务重启时运行被中断，已经自动续跑 %d 次仍未完成，不再续跑，请检查步骤「%s」", run.Resumed, run.Current))
			continue
		}
		run.Resumed++
		if i := indexOf(d, run.Current); i >= 0 {
			step := d.Steps[i]
			switch e.writeKind(step) {
			case "write":
				res.Gated++
				msg := fmt.Sprintf("服务重启时，步骤「%s」（%s）可能已经执行了一半。请先到业务系统确认它有没有生效：没有生效再同意重新执行；已经生效请拒绝，避免重复写入。",
					firstNonEmpty(step.Name, step.ID), stepTarget(step))
				e.wait(run, StepResult{ID: step.ID, Name: step.Name, Type: step.Type, Status: "waiting_approval", Input: msg, StartedAt: time.Now().UTC()}, msg)
				e.publish(run)
				slog.Info("中断在写操作上的工作流运行改为等待确认", "run", run.ID, "workflow", run.Workflow, "step", step.ID)
				continue
			case "loop":
				fail(fmt.Sprintf("服务重启时循环步骤「%s」执行到一半，循环里有写操作，无法判断已经处理到第几项，没有续跑。请到业务系统检查后重新运行", firstNonEmpty(step.Name, step.ID)))
				continue
			}
		}
		res.Resumed++
		slog.Info("续跑中断的工作流运行", "run", run.ID, "workflow", run.Workflow, "step", run.Current)
		e.publish(run)
		e.background(ctx, d, run, func(ctx context.Context) { e.execute(ctx, d, run) })
	}
	return res
}

// writeKind 判断一个步骤重新执行是否可能重复写入：write 表示单个写操作，loop 表示循环体里有写操作，空字符串表示可以放心重跑。
func (e *Engine) writeKind(s Step) string {
	switch s.Type {
	case "tool":
		if e.Tools == nil {
			return "write"
		}
		t, ok := e.Tools.Get(s.Tool)
		if !ok || t.Risk.NeedsConfirm() {
			return "write"
		}
	case "http":
		m := strings.ToUpper(strings.TrimSpace(s.Method))
		if m == "" {
			m = "GET"
		}
		if httpWrites(m) {
			return "write"
		}
	case "loop":
		if s.Do != nil && e.writeKind(*s.Do) != "" {
			return "loop"
		}
	}
	return ""
}

func stepTarget(s Step) string {
	switch s.Type {
	case "tool":
		return "写操作 " + s.Tool
	case "http":
		return strings.TrimSpace(s.Method + " " + s.URL)
	}
	return s.Type
}
