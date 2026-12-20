package agent

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
)

// ErrNoPending 表示没有等待确认的操作。
var ErrNoPending = errors.New("没有等待确认的操作（可能已处理或已过期）")

// PendingTTL 是等待确认的最长时间，超过后不能再确认，需要重新提问。
const PendingTTL = 24 * time.Hour

// savedRun 是等待确认的运行的完整快照：确认时要从断点接着跑，所以对话消息、已用工具、引用和链路记录都要存下来。
type savedRun struct {
	ID            string        `json:"id"`
	Agent         string        `json:"agent"`
	PromptVersion string        `json:"promptVersion"`
	Citations     []rag.Hit     `json:"citations,omitempty"`
	Pending       *PendingCall  `json:"pending"`
	ToolsUsed     []string      `json:"toolsUsed,omitempty"`
	Messages      []llm.Message `json:"messages"`
	Trace         trace.Record  `json:"trace"`
	Step          int           `json:"step"`
	Started       time.Time     `json:"started"`
	SavedAt       time.Time     `json:"savedAt"`
}

func (a *Agent) savePending(run *Run) {
	if a.Pending == nil {
		return
	}
	now := a.Now().UTC()
	s := savedRun{ID: run.ID, Agent: run.Agent, PromptVersion: run.PromptVersion, Citations: run.Citations, Pending: run.Pending, ToolsUsed: run.ToolsUsed,
		Messages: run.Messages, Trace: run.Trace, Step: run.step, Started: run.started, SavedAt: now}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Pending.Put(ctx, run.ID, s); err != nil {
		slog.Warn("保存待确认的操作失败，服务重启后将无法确认", "run", run.ID, "err", err)
	}
	// 顺手清掉过期没人处理的（用户提问后一直没点确认或拒绝）
	if old, err := store.Load[savedRun](ctx, a.Pending, 0); err == nil {
		for _, o := range old {
			if o.ID != run.ID && now.Sub(o.SavedAt) > PendingTTL {
				_ = a.Pending.Delete(ctx, o.ID)
			}
		}
	}
}

func (a *Agent) dropPending(id string) {
	if a.Pending == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = a.Pending.Delete(ctx, id)
}

// loadPending 从持久化里恢复等待确认的运行（服务重启后）。过期或智能体已删除时返回 false。
func (a *Agent) loadPending(ctx context.Context, id string) (*Run, bool) {
	if a.Pending == nil {
		return nil, false
	}
	var s savedRun
	if err := a.Pending.Get(ctx, id, &s); err != nil || s.Pending == nil {
		return nil, false
	}
	p, ok := a.Profiles[s.Agent]
	if !ok || a.Now().UTC().Sub(s.SavedAt) > PendingTTL {
		a.dropPending(id)
		return nil, false
	}
	return &Run{ID: s.ID, Agent: s.Agent, PromptVersion: s.PromptVersion, Status: "waiting_confirm", Citations: s.Citations, Pending: s.Pending, ToolsUsed: s.ToolsUsed,
		Messages: s.Messages, Trace: s.Trace, profile: p, step: s.Step, started: s.Started}, true
}

func (a *Agent) claim(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.claimed == nil {
		a.claimed = map[string]bool{}
	}
	if a.claimed[id] {
		return false
	}
	a.claimed[id] = true
	return true
}

func (a *Agent) unclaim(id string) {
	a.mu.Lock()
	delete(a.claimed, id)
	a.mu.Unlock()
}
