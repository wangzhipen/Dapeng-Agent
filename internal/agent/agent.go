// Package agent 是智能体运行时：ReAct 式“思考 → 调用工具 → 观察结果 → 再思考”的循环。
//
// 关键设计（沿用并简化自 Server-Planel 内置 AI 助手）：
//   - 原生 function calling，参数先按 JSON Schema 校验再执行，模型写错参数会收到错误并自行修正；
//   - 写操作（工单创建、状态修改等）暂停运行、返回确认卡，用户批准后从断点继续；
//   - 步数上限、单个工具超时、工具结果截断，防止死循环和 token 爆炸；
//   - 知识库检索结果统一编号，前端按编号展示引用来源；
//   - 每次运行写入 trace，用于指标统计和效果调优。
package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
)

// Profile 是一个业务智能体：用哪个提示词、能用哪些工具。
type Profile struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description"`
	Prompt      string   `yaml:"prompt" json:"prompt"`
	Tools       []string `yaml:"tools" json:"tools"`
	Examples    []string `yaml:"examples" json:"examples"`
	MaxSteps    int      `yaml:"max_steps" json:"maxSteps"`
	// Knowledge 是知识范围：只检索这些分类的文档（分类默认是文档所在目录，管理员可以在知识库页面补充）。为空表示整个知识库。
	Knowledge []string `yaml:"knowledge" json:"knowledge,omitempty"`
}

// LoadProfiles 读取 agents.yaml。
func LoadProfiles(path string) ([]Profile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Agents []Profile `yaml:"agents"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	if len(file.Agents) == 0 {
		return nil, errors.New("agents.yaml 中没有智能体")
	}
	return file.Agents, nil
}

// Event 是推送给前端的流式事件。
type Event struct {
	Type  string `json:"type"` // start | thinking | delta | tool_call | tool_result | confirm | citations | done | error
	RunID string `json:"runId"`
	Data  any    `json:"data,omitempty"`
}

// PendingCall 是等待用户确认的工具调用。
type PendingCall struct {
	Call    llm.ToolCall   `json:"call"`
	Tool    string         `json:"tool"`
	Risk    tools.Risk     `json:"risk"`
	Args    map[string]any `json:"args"`
	Summary string         `json:"summary"`
	// Similar 是疑似重复的已有记录（例如相同的未关闭工单），确认卡片上提示用户。
	Similar []tools.Similar `json:"similar,omitempty"`
	// Remaining 是同一轮里排在它后面、还没处理的工具调用，确认后接着处理。
	Remaining []llm.ToolCall `json:"remaining,omitempty"`
}

// Run 是一次运行的状态。
type Run struct {
	ID            string         `json:"id"`
	Agent         string         `json:"agent"`
	PromptVersion string         `json:"promptVersion"`
	Status        string         `json:"status"`
	Answer        string         `json:"answer"`
	Reasoning     string         `json:"reasoning,omitempty"`
	Citations     []rag.Hit      `json:"citations"`
	Pending       *PendingCall   `json:"pending,omitempty"`
	DryRunCalls   []llm.ToolCall `json:"dryRunCalls,omitempty"`
	ToolsUsed     []string       `json:"toolsUsed"`
	// Unverified 是回答里在引用、工具结果和对话中都找不到的数字（可能是模型推算或编的），页面上提示用户核对。
	Unverified []string      `json:"unverified,omitempty"`
	Messages   []llm.Message `json:"-"`
	Trace      trace.Record  `json:"-"`
	profile    Profile
	step       int
	started    time.Time
	pausedAt   time.Time
}

// Input 是一次对话的输入。
type Input struct {
	Agent         string
	History       []Turn // 之前的 user/assistant 消息（不含 system）
	Question      string
	PromptVersion string // 为空用生效版本；评测时指定版本做 A/B 对比
	// DryRunWrites：写操作不执行也不等待确认，只记录“打算调用”（评测用）。
	DryRunWrites bool
	Kind         string
}

// Agent 是智能体运行时。
type Agent struct {
	Model    llm.ChatModel
	Tools    *tools.Registry
	Prompts  *prompt.Store
	Traces   *trace.Store
	Profiles map[string]Profile
	Order    []string
	// ToolTimeout 单个工具调用超时。
	ToolTimeout time.Duration
	// MaxToolResult 工具结果写回对话时最多保留的字符数。
	MaxToolResult int
	// MaxContextTokens 发送给模型的上下文预算（估算 token 数），超过时按预算裁剪最早历史。
	MaxContextTokens int
	// Now 用于测试。
	Now func() time.Time

	// Pending 保存等待确认的运行，服务重启后用户仍然可以确认或拒绝。为空时只放在内存里。
	Pending *store.Collection
	// OnToolDone 在工具成功执行后调用，用于触发事件联动（如创建工单后自动触发工单分派工作流）。
	OnToolDone func(ctx context.Context, toolName string, args map[string]any, result any, source string) []map[string]any

	mu      sync.Mutex
	waiting map[string]*Run
	claimed map[string]bool // 正在处理确认的运行，防止同一个写操作被两个请求同时确认、执行两次
}

// New 创建运行时。
func New(model llm.ChatModel, reg *tools.Registry, prompts *prompt.Store, traces *trace.Store, profiles []Profile) *Agent {
	a := &Agent{Model: model, Tools: reg, Prompts: prompts, Traces: traces, Profiles: map[string]Profile{},
		ToolTimeout: 30 * time.Second, MaxToolResult: 6000, MaxContextTokens: 24000, Now: time.Now, waiting: map[string]*Run{}}
	for _, p := range profiles {
		if p.MaxSteps <= 0 {
			p.MaxSteps = 6
		}
		a.Profiles[p.ID] = p
		a.Order = append(a.Order, p.ID)
	}
	return a
}

// ListProfiles 按配置顺序返回智能体。
func (a *Agent) ListProfiles() []Profile {
	out := make([]Profile, 0, len(a.Order))
	for _, id := range a.Order {
		out = append(out, a.Profiles[id])
	}
	return out
}

func newID(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// ErrUnknownAgent 表示智能体不存在。
var ErrUnknownAgent = errors.New("智能体不存在")

// Chat 开始一次运行。emit 接收流式事件，可为 nil。
func (a *Agent) Chat(ctx context.Context, in Input, emit func(Event)) (*Run, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	p, ok := a.Profiles[in.Agent]
	if !ok {
		if in.Agent == "" && len(a.Order) > 0 {
			p = a.Profiles[a.Order[0]]
		} else {
			return nil, ErrUnknownAgent
		}
	}
	q := strings.TrimSpace(in.Question)
	if q == "" {
		return nil, errors.New("问题不能为空")
	}
	if len([]rune(q)) > 4000 {
		return nil, errors.New("问题太长（最多 4000 字）")
	}
	version := in.PromptVersion
	tpl, err := a.Prompts.Get(p.Prompt, version)
	if err != nil && version != "" && in.Kind == "eval" {
		// 评测按版本号对比时，没有该版本的智能体回退到生效版本，保证同一评测集可以覆盖所有智能体
		tpl, err = a.Prompts.Get(p.Prompt, "")
	}
	if err != nil {
		return nil, err
	}
	system, _, err := a.Prompts.Render(p.Prompt, tpl.Version, map[string]string{
		"agent_name": p.Name,
		"today":      a.Now().Format("2006-01-02"),
		"tools":      toolNames(a.Tools.Specs(p.Tools)),
	})
	if err != nil {
		return nil, err
	}
	hist := historyMessages(in.History)
	// 把压缩回顾并入唯一的一条 system 消息，兼容禁止多条 system 消息的网关（如部分 Anthropic/Gemini/vLLM 代理）
	if len(hist) > 0 && hist[0].Role == "system" {
		system = system + "\n\n" + hist[0].Content
		hist = hist[1:]
	}
	msgs := make([]llm.Message, 0, len(hist)+2)
	msgs = append(msgs, llm.Message{Role: "system", Content: system})
	msgs = append(msgs, hist...)
	msgs = append(msgs, llm.Message{Role: "user", Content: q})
	if a.MaxContextTokens > 0 {
		msgs = llm.FitMessages(msgs, a.MaxContextTokens)
	}
	kind := in.Kind
	if kind == "" {
		kind = "chat"
	}
	run := &Run{ID: newID("run_"), Agent: p.ID, PromptVersion: tpl.Version, Status: "running", Messages: msgs, profile: p, started: a.Now()}
	run.Trace = trace.Record{ID: run.ID, Kind: kind, Agent: p.ID, PromptVersion: tpl.Version, Model: a.Model.Name(), Question: q, StartedAt: run.started}
	emit(Event{Type: "start", RunID: run.ID, Data: map[string]any{"agent": p.ID, "promptVersion": tpl.Version, "model": a.Model.Name()}})
	return run, a.loop(ctx, run, in.DryRunWrites, emit)
}

// Confirm 处理用户对写操作的确认：approve=true 执行，false 拒绝；然后从断点继续。
func (a *Agent) Confirm(ctx context.Context, runID string, approve bool, emit func(Event)) (*Run, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	if !a.claim(runID) {
		return nil, ErrNoPending // 另一个请求正在处理同一个确认
	}
	defer a.unclaim(runID)
	a.mu.Lock()
	run, ok := a.waiting[runID]
	if ok {
		delete(a.waiting, runID)
	}
	a.mu.Unlock()
	if a.Pending != nil {
		// 以持久化的记录为准：内存里没有时（服务重启过）从这里恢复；记录已被删掉说明已经处理过
		saved, found := a.loadPending(ctx, runID)
		if !found {
			return nil, ErrNoPending
		}
		if !ok {
			run, ok = saved, true
		}
	}
	if !ok || run.Pending == nil {
		return nil, ErrNoPending
	}
	a.dropPending(runID)
	pending := run.Pending
	run.Pending = nil
	run.Status = "running"
	tool, okTool := a.Tools.Get(pending.Tool)
	approved := approve
	if approve {
		if !okTool || tool == nil {
			a.toolError(run, pending.Call, fmt.Errorf("工具 %s 已被停用或删除，无法执行", pending.Tool), emit)
		} else {
			a.execute(ctx, run, tool, pending.Call, pending.Args, &approved, emit)
		}
	} else {
		run.Messages = append(run.Messages, llm.Message{Role: "tool", ToolCallID: pending.Call.ID, Name: pending.Tool, Content: `{"status":"rejected","message":"用户拒绝执行该操作，请不要重试，向用户说明即可。"}`})
		run.Trace.Steps = append(run.Trace.Steps, trace.Step{Type: "approval", Name: pending.Tool, Input: pending.Call.Arguments, Approved: &approved, Risk: string(pending.Risk)})
		emit(Event{Type: "tool_result", RunID: run.ID, Data: map[string]any{"id": pending.Call.ID, "tool": pending.Tool, "rejected": true}})
	}
	if a.handleCalls(ctx, run, pending.Remaining, false, emit) {
		return run, nil
	}
	return run, a.loop(ctx, run, false, emit)
}

// Waiting 返回等待确认的运行。
func (a *Agent) Waiting(runID string) (*Run, bool) {
	a.mu.Lock()
	r, ok := a.waiting[runID]
	if ok && !r.pausedAt.IsZero() && a.Now().UTC().Sub(r.pausedAt) > PendingTTL {
		delete(a.waiting, runID)
		ok = false
	}
	a.mu.Unlock()
	if ok {
		return r, true
	}
	return a.loadPending(context.Background(), runID)
}

func (a *Agent) loop(ctx context.Context, run *Run, dryRun bool, emit func(Event)) error {
	specs := a.Tools.Specs(run.profile.Tools)
	onReason := func(d string) {
		emit(Event{Type: "thinking", RunID: run.ID, Data: d})
	}
	for run.step < run.profile.MaxSteps {
		run.step++
		start := time.Now()
		msgs := run.Messages
		if a.MaxContextTokens > 0 {
			msgs = llm.FitMessages(msgs, a.MaxContextTokens)
		}
		resp, err := a.Model.Chat(ctx, llm.Request{Messages: msgs, Tools: specs, Temperature: 0.2, OnReasoning: onReason}, func(d string) {
			emit(Event{Type: "delta", RunID: run.ID, Data: d})
		})
		step := trace.Step{Type: "llm", Name: a.Model.Name(), Tokens: resp.Usage.TotalTokens, DurationMS: time.Since(start).Milliseconds()}
		if err != nil {
			step.Error = err.Error()
			run.Trace.Steps = append(run.Trace.Steps, step)
			if errors.Is(ctx.Err(), context.Canceled) {
				// 用户点了「停止」或关掉了页面：记为已取消，不算失败
				return a.finish(run, "cancelled", ctx.Err(), emit)
			}
			return a.finish(run, "error", err, emit)
		}
		if resp.Reasoning != "" {
			if run.Reasoning != "" {
				run.Reasoning += "\n\n"
			}
			run.Reasoning += resp.Reasoning
		}
		if len(resp.ToolCalls) > 0 {
			names := make([]string, len(resp.ToolCalls))
			for i, c := range resp.ToolCalls {
				names[i] = c.Name
			}
			step.Output = "调用工具: " + strings.Join(names, ", ")
		} else {
			step.Output = truncate(resp.Content, 500)
		}
		run.Trace.Steps = append(run.Trace.Steps, step)
		run.Trace.Tokens += resp.Usage.TotalTokens
		run.Messages = append(run.Messages, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
		if len(resp.ToolCalls) == 0 {
			run.Answer = resp.Content
			return a.finish(run, "done", nil, emit)
		}
		if a.handleCalls(ctx, run, resp.ToolCalls, dryRun, emit) {
			return nil // 等待确认
		}
	}
	// 步数用尽：再给模型一次机会，不带工具，基于已有信息直接作答
	start := time.Now()
	finalMsgs := append(append([]llm.Message(nil), run.Messages...), llm.Message{Role: "user", Content: "已达到工具调用次数上限，请根据目前获得的信息直接回答；信息不足就说明还缺什么。"})
	if a.MaxContextTokens > 0 {
		finalMsgs = llm.FitMessages(finalMsgs, a.MaxContextTokens)
	}
	resp, err := a.Model.Chat(ctx, llm.Request{Messages: finalMsgs, OnReasoning: onReason}, func(d string) {
		emit(Event{Type: "delta", RunID: run.ID, Data: d})
	})
	step := trace.Step{Type: "llm", Name: a.Model.Name(), Tokens: resp.Usage.TotalTokens, DurationMS: time.Since(start).Milliseconds()}
	if err != nil {
		step.Error = err.Error()
		run.Trace.Steps = append(run.Trace.Steps, step)
		if errors.Is(ctx.Err(), context.Canceled) {
			return a.finish(run, "cancelled", ctx.Err(), emit)
		}
		return a.finish(run, "error", err, emit)
	}
	if resp.Reasoning != "" {
		if run.Reasoning != "" {
			run.Reasoning += "\n\n"
		}
		run.Reasoning += resp.Reasoning
	}
	step.Output = truncate(resp.Content, 500)
	run.Trace.Steps = append(run.Trace.Steps, step)
	run.Answer = resp.Content
	run.Messages = append(run.Messages, llm.Message{Role: "assistant", Content: resp.Content})
	run.Trace.Tokens += resp.Usage.TotalTokens
	return a.finish(run, "done", nil, emit)
}

// handleCalls 依次处理工具调用；遇到需要确认的写操作时挂起并返回 true。
func (a *Agent) handleCalls(ctx context.Context, run *Run, calls []llm.ToolCall, dryRun bool, emit func(Event)) bool {
	for i, call := range calls {
		tool, ok := a.Tools.Get(call.Name)
		if !ok || !allowed(run.profile.Tools, call.Name) {
			a.toolError(run, call, fmt.Errorf("工具 %s 不存在或该智能体无权使用", call.Name), emit)
			continue
		}
		args, err := tools.ParseArgs(tool, call.Arguments)
		if err != nil {
			a.toolError(run, call, err, emit)
			continue
		}
		emit(Event{Type: "tool_call", RunID: run.ID, Data: map[string]any{"id": call.ID, "tool": call.Name, "args": args, "risk": tool.Risk}})
		if tool.Risk.NeedsConfirm() {
			if dryRun {
				run.DryRunCalls = append(run.DryRunCalls, call)
				run.ToolsUsed = append(run.ToolsUsed, call.Name)
				run.Messages = append(run.Messages, llm.Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: `{"status":"dry_run","message":"评测模式：写操作未执行。请告诉用户你将要执行的操作。"}`})
				continue
			}
			run.Pending = &PendingCall{Call: call, Tool: call.Name, Risk: tool.Risk, Args: args, Summary: summarize(tool, args), Remaining: append([]llm.ToolCall(nil), calls[i+1:]...)}
			if tool.Dedupe != nil {
				// 查重失败不影响确认流程，只是不提示
				dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				sim, err := tools.FindSimilar(dctx, a.Tools, tool, args)
				cancel()
				if err != nil {
					slog.Warn("写操作查重失败", "tool", call.Name, "err", err)
				}
				run.Pending.Similar = sim
			}
			run.Status = "waiting_confirm"
			run.pausedAt = a.Now().UTC()
			a.mu.Lock()
			a.waiting[run.ID] = run
			// 顺手清理内存里已超时的待确认运行，避免无持久化时泄漏
			for id, wr := range a.waiting {
				if id != run.ID && !wr.pausedAt.IsZero() && run.pausedAt.Sub(wr.pausedAt) > PendingTTL {
					delete(a.waiting, id)
				}
			}
			a.mu.Unlock()
			a.savePending(run)
			run.Trace.Status = "waiting_confirm"
			run.Trace.DurationMS = time.Since(run.started).Milliseconds()
			a.save(run)
			emit(Event{Type: "confirm", RunID: run.ID, Data: run.Pending})
			return true
		}
		a.execute(ctx, run, tool, call, args, nil, emit)
	}
	return false
}

func allowed(list []string, name string) bool {
	if len(list) == 0 {
		return true
	}
	for _, n := range list {
		if n == name {
			return true
		}
	}
	return false
}

func (a *Agent) toolError(run *Run, call llm.ToolCall, err error, emit func(Event)) {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	run.Messages = append(run.Messages, llm.Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: string(b)})
	run.Trace.Steps = append(run.Trace.Steps, trace.Step{Type: "tool", Name: call.Name, Input: call.Arguments, Error: err.Error()})
	emit(Event{Type: "tool_result", RunID: run.ID, Data: map[string]any{"id": call.ID, "tool": call.Name, "error": err.Error()}})
}

func (a *Agent) execute(ctx context.Context, run *Run, tool *tools.Tool, call llm.ToolCall, args map[string]any, approved *bool, emit func(Event)) {
	var recentQ []string
	for _, m := range run.Messages {
		if m.Role == "user" && strings.TrimSpace(m.Content) != "" {
			recentQ = append(recentQ, m.Content)
		}
	}
	if len(recentQ) > 4 {
		recentQ = recentQ[len(recentQ)-4:]
	}
	tctx, cancel := context.WithTimeout(rag.WithHistory(rag.WithScope(ctx, run.profile.Knowledge), recentQ), a.ToolTimeout)
	start := time.Now()
	out, err := tool.Run(tctx, args)
	cancel()
	step := trace.Step{Type: "tool", Name: call.Name, Input: call.Arguments, DurationMS: time.Since(start).Milliseconds(), Risk: string(tool.Risk), Approved: approved}
	run.ToolsUsed = append(run.ToolsUsed, call.Name)
	if err != nil {
		step.Error = err.Error()
		run.Trace.Steps = append(run.Trace.Steps, step)
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		run.Messages = append(run.Messages, llm.Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: string(b)})
		emit(Event{Type: "tool_result", RunID: run.ID, Data: map[string]any{"id": call.ID, "tool": call.Name, "error": err.Error()}})
		return
	}
	// 知识库结果统一编号：同一次回答里多次检索，编号不重复
	if m, ok := out.(map[string]any); ok {
		if hits, ok := m["hits"].([]rag.Hit); ok {
			for i := range hits {
				hits[i].N = len(run.Citations) + 1
				run.Citations = append(run.Citations, hits[i])
			}
			m["hits"] = hits
			emit(Event{Type: "citations", RunID: run.ID, Data: run.Citations})
		}
	}
	var triggered []map[string]any
	if a.OnToolDone != nil {
		triggered = a.OnToolDone(ctx, call.Name, args, out, "agent:"+run.Agent)
	}
	toolOut := out
	if len(triggered) > 0 {
		// 仅在不破坏原始结构的情况下把联动触发的工作流信息附给模型，方便模型明确告知用户
		if b0, merr := json.Marshal(out); merr == nil {
			var obj map[string]any
			if json.Unmarshal(b0, &obj) == nil && obj != nil {
				obj["_triggeredWorkflows"] = triggered
				toolOut = obj
			}
		}
	}
	b, _ := json.Marshal(toolOut)
	content := truncate(string(b), a.MaxToolResult)
	step.Output = truncate(content, 800)
	run.Trace.Steps = append(run.Trace.Steps, step)
	run.Messages = append(run.Messages, llm.Message{Role: "tool", ToolCallID: call.ID, Name: call.Name, Content: content})
	evData := map[string]any{"id": call.ID, "tool": call.Name, "result": out}
	if len(triggered) > 0 {
		evData["triggeredWorkflows"] = triggered
	}
	emit(Event{Type: "tool_result", RunID: run.ID, Data: evData})
}

func (a *Agent) finish(run *Run, status string, err error, emit func(Event)) error {
	if status == "done" && (len(run.Citations) > 0 || len(run.ToolsUsed) > 0) {
		run.Unverified = UnverifiedNumbers(run.Answer, run.Messages, run.Citations)
		if len(run.Unverified) > 0 {
			run.Trace.Steps = append(run.Trace.Steps, trace.Step{Type: "check", Name: "数字核对", Output: "引用和查询结果里没有找到：" + strings.Join(run.Unverified, "、")})
		}
	}
	run.Status = status
	run.Trace.Status = status
	run.Trace.Answer = run.Answer
	run.Trace.Citations = len(run.Citations)
	run.Trace.DurationMS = time.Since(run.started).Milliseconds()
	if err != nil {
		run.Trace.Error = err.Error()
	}
	a.save(run)
	if err != nil {
		emit(Event{Type: "error", RunID: run.ID, Data: err.Error()})
		return err
	}
	doneData := map[string]any{"answer": run.Answer, "citations": run.Citations, "tokens": run.Trace.Tokens, "durationMs": run.Trace.DurationMS, "tools": run.ToolsUsed, "unverified": run.Unverified}
	if run.Reasoning != "" {
		doneData["reasoning"] = run.Reasoning
	}
	emit(Event{Type: "done", RunID: run.ID, Data: doneData})
	return nil
}

func (a *Agent) save(run *Run) {
	if a.Traces != nil {
		_ = a.Traces.Save(run.Trace)
	}
}

// summarize 给确认卡片生成一句人能看懂的标题，例如「创建一张新工单：三楼打印机卡纸无法打印」。
// 动作取工具说明里第一个标点之前的部分；对象取参数里的标题、名称一类字段。完整参数由前端另外列出。
func summarize(tool *tools.Tool, args map[string]any) string {
	action := strings.TrimSpace(tool.Spec.Description)
	if i := strings.IndexAny(action, "（(，,。；;：:\n"); i > 0 {
		action = strings.TrimSpace(action[:i])
	}
	if action == "" {
		action = tool.Spec.Name
	}
	for _, k := range []string{"title", "name", "subject", "summary", "id", "ticket_id", "order_id", "host"} {
		if v, ok := args[k]; ok {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return action + "：" + truncate(s, 60)
			}
		}
	}
	return action
}

func toolNames(specs []llm.ToolSpec) string {
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	return strings.Join(names, ", ")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…(已截断)"
}
