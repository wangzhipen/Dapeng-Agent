package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

type scriptModel struct {
	turns []llm.Response
	seen  [][]llm.Message
	idx   int
}

func (m *scriptModel) Name() string { return "script" }
func (m *scriptModel) Chat(_ context.Context, req llm.Request, onDelta func(string)) (llm.Response, error) {
	m.seen = append(m.seen, append([]llm.Message(nil), req.Messages...))
	r := m.turns[min(m.idx, len(m.turns)-1)]
	m.idx++
	if r.Reasoning != "" && req.OnReasoning != nil {
		req.OnReasoning(r.Reasoning)
	}
	if r.Content != "" && onDelta != nil {
		onDelta(r.Content)
	}
	return r, nil
}

func TestAgentConfirmMissingToolDoesNotPanicAndStreamsThinking(t *testing.T) {
	ps, err := prompt.Load("../../prompts", nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	shared := tools.NewRegistry()
	_ = shared.Register(&tools.Tool{
		Spec: llm.ToolSpec{Name: "w_op", Description: "写操作", Parameters: tools.Schema(nil, map[string]map[string]any{})},
		Risk: tools.RiskWrite,
		Run:  func(context.Context, map[string]any) (any, error) { return map[string]any{"ok": true}, nil },
	})
	reg.SetShared(shared)

	m := &scriptModel{turns: []llm.Response{
		{Reasoning: "准备调用写操作", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "w_op", Arguments: "{}"}}},
		{Reasoning: "工具不可用，告知用户", Content: "工具已停用，无法执行。"},
	}}
	ag := New(m, reg, ps, nil, []Profile{{ID: "p", Name: "助手", Prompt: "assistant", Tools: []string{"w_op"}, MaxSteps: 4}})

	// 构造超过 20 条历史，验证只发送唯一一条 system 消息
	var hist []Turn
	for i := 0; i < 12; i++ {
		hist = append(hist, Turn{Role: "user", Content: "问"}, Turn{Role: "assistant", Content: "答"})
	}
	var thinkEvents []string
	run, err := ag.Chat(context.Background(), Input{Agent: "p", History: hist, Question: "执行"}, func(e Event) {
		if e.Type == "thinking" {
			thinkEvents = append(thinkEvents, e.Data.(string))
		}
	})
	if err != nil || run.Status != "waiting_confirm" {
		t.Fatalf("应暂停等待确认：%+v %v", run, err)
	}
	sysCount := 0
	for _, msg := range m.seen[0] {
		if msg.Role == "system" {
			sysCount++
		}
	}
	if sysCount != 1 || !strings.Contains(m.seen[0][0].Content, "更早的对话回顾") {
		t.Fatalf("应合并为唯一一条 system 消息：count=%d", sysCount)
	}

	// 热重载移除 w_op 工具后，点确认不应 panic，而是优雅报错并由模型收尾
	reg.SetShared(tools.NewRegistry())
	resumed, err := ag.Confirm(context.Background(), run.ID, true, func(e Event) {
		if e.Type == "thinking" {
			thinkEvents = append(thinkEvents, e.Data.(string))
		}
	})
	if err != nil || resumed.Status != "done" || len(thinkEvents) != 2 {
		t.Fatalf("热删工具后确认应优雅恢复且推送 thinking：%+v %v %v", resumed, err, thinkEvents)
	}
}
