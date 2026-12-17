// Package workflow 是工作流编排引擎：用 YAML 把“查数据 → 检索知识 → 大模型判断 → 条件分支 → 人工审批 → 调用业务系统”
// 串成可重复执行的自动化流程。
//
// 步骤类型：
//   - tool      调用工具/业务系统接口；写操作默认暂停等人工审批，除非步骤显式声明 auto_approve
//   - retrieve  在知识库检索
//   - llm       用指定提示词调用大模型，可要求输出 JSON 供后续步骤使用
//   - agent     让某个智能体回答一个问题（写操作只预演、不执行）
//   - condition 条件分支（==、!=、contains、>、<）
//   - approval  人工审批节点（human-in-the-loop）
//
// 变量用 {{inputs.x}}、{{steps.<id>.<字段>}} 引用前面步骤的输出。
package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
)

// Definition 是一个工作流定义。
type Definition struct {
	ID          string  `yaml:"id" json:"id"`
	Name        string  `yaml:"name" json:"name"`
	Description string  `yaml:"description" json:"description"`
	Inputs      []Input `yaml:"inputs" json:"inputs"`
	Steps       []Step  `yaml:"steps" json:"steps"`
	Output      string  `yaml:"output" json:"output"`
	// Schedule 例如 "@every 1h"、"@daily 09:00"，由 automation 包按时触发。
	Schedule       string            `yaml:"schedule" json:"schedule,omitempty"`
	ScheduleInputs map[string]string `yaml:"schedule_inputs" json:"scheduleInputs,omitempty"`
}

// Input 是工作流的入参。
type Input struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
	Required    bool   `yaml:"required" json:"required"`
	Default     string `yaml:"default" json:"default,omitempty"`
}

// Step 是一个步骤。
type Step struct {
	ID          string         `yaml:"id" json:"id"`
	Name        string         `yaml:"name" json:"name"`
	Type        string         `yaml:"type" json:"type"`
	Tool        string         `yaml:"tool,omitempty" json:"tool,omitempty"`
	Args        map[string]any `yaml:"args,omitempty" json:"args,omitempty"`
	AutoApprove bool           `yaml:"auto_approve,omitempty" json:"autoApprove,omitempty"`
	Query       string         `yaml:"query,omitempty" json:"query,omitempty"`
	TopK        int            `yaml:"top_k,omitempty" json:"topK,omitempty"`
	Prompt      string         `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Vars        map[string]any `yaml:"vars,omitempty" json:"vars,omitempty"`
	JSON        bool           `yaml:"json,omitempty" json:"json,omitempty"`
	Agent       string         `yaml:"agent,omitempty" json:"agent,omitempty"`
	Question    string         `yaml:"question,omitempty" json:"question,omitempty"`
	If          string         `yaml:"if,omitempty" json:"if,omitempty"`
	Then        string         `yaml:"then,omitempty" json:"then,omitempty"`
	Else        string         `yaml:"else,omitempty" json:"else,omitempty"`
	Message     string         `yaml:"message,omitempty" json:"message,omitempty"`
	Next        string         `yaml:"next,omitempty" json:"next,omitempty"`
	// ContinueOnError 失败时继续执行后续步骤（输出为 {"error": ...}）。
	ContinueOnError bool `yaml:"continue_on_error,omitempty" json:"continueOnError,omitempty"`
}

// StepResult 是步骤执行结果。
type StepResult struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Type       string    `json:"type"`
	Status     string    `json:"status"` // succeeded | failed | skipped | waiting_approval | rejected
	Input      any       `json:"input,omitempty"`
	Output     any       `json:"output,omitempty"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	DurationMS int64     `json:"durationMs"`
}

// Run 是一次工作流运行。
type Run struct {
	ID         string            `json:"id"`
	Workflow   string            `json:"workflow"`
	Status     string            `json:"status"` // running | waiting_approval | succeeded | failed | rejected
	Inputs     map[string]string `json:"inputs"`
	Steps      []StepResult      `json:"steps"`
	Output     any               `json:"output,omitempty"`
	Error      string            `json:"error,omitempty"`
	Trigger    string            `json:"trigger"` // manual | webhook | schedule
	Current    string            `json:"current,omitempty"`
	Approval   string            `json:"approval,omitempty"` // 等待审批时展示的说明
	CreatedAt  time.Time         `json:"createdAt"`
	FinishedAt *time.Time        `json:"finishedAt,omitempty"`
	outputs    map[string]any
}

// Engine 执行工作流。
type Engine struct {
	Defs    map[string]Definition
	Tools   *tools.Registry
	KB      *rag.KB
	Model   llm.ChatModel
	Prompts *prompt.Store
	Agent   *agent.Agent
	Traces  *trace.Store
	// MaxSteps 防止条件跳转造成死循环。
	MaxSteps int

	mu   sync.Mutex
	runs map[string]*Run
	col  *store.Collection
}

// keepRuns 是内存里保留的运行记录数；更早的记录仍在持久化层，可以按需清理。
const keepRuns = 300

var (
	ErrNotFound = errors.New("工作流不存在")
	ErrInvalid  = errors.New("工作流定义不合法")
)

// LoadDefinitions 读取目录下的 *.yaml 工作流并做静态校验。
func LoadDefinitions(dir string) (map[string]Definition, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	out := map[string]Definition{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var d Definition
		if err := yaml.Unmarshal(data, &d); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if err := Validate(d); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out[d.ID] = d
	}
	return out, nil
}

// Validate 检查步骤 ID 唯一、跳转目标存在、必要字段齐全。
func Validate(d Definition) error {
	if d.ID == "" || len(d.Steps) == 0 {
		return fmt.Errorf("%w: 缺少 id 或 steps", ErrInvalid)
	}
	ids := map[string]bool{}
	for _, s := range d.Steps {
		if s.ID == "" || ids[s.ID] {
			return fmt.Errorf("%w: 步骤 id 为空或重复 (%q)", ErrInvalid, s.ID)
		}
		ids[s.ID] = true
	}
	target := func(name string) bool { return name == "" || name == "end" || ids[name] }
	for _, s := range d.Steps {
		switch s.Type {
		case "tool":
			if s.Tool == "" {
				return fmt.Errorf("%w: 步骤 %s 缺少 tool", ErrInvalid, s.ID)
			}
		case "retrieve":
			if s.Query == "" {
				return fmt.Errorf("%w: 步骤 %s 缺少 query", ErrInvalid, s.ID)
			}
		case "llm":
			if s.Prompt == "" {
				return fmt.Errorf("%w: 步骤 %s 缺少 prompt", ErrInvalid, s.ID)
			}
		case "agent":
			if s.Question == "" {
				return fmt.Errorf("%w: 步骤 %s 缺少 question", ErrInvalid, s.ID)
			}
		case "condition":
			if s.If == "" || s.Then == "" {
				return fmt.Errorf("%w: 步骤 %s 缺少 if/then", ErrInvalid, s.ID)
			}
		case "approval":
		default:
			return fmt.Errorf("%w: 步骤 %s 类型 %q 不支持", ErrInvalid, s.ID, s.Type)
		}
		for _, t := range []string{s.Next, s.Then, s.Else} {
			if !target(t) {
				return fmt.Errorf("%w: 步骤 %s 跳转到不存在的步骤 %q", ErrInvalid, s.ID, t)
			}
		}
	}
	return nil
}

// NewEngine 创建引擎；col 非空时持久化运行记录，启动时加载最近的记录。
func NewEngine(defs map[string]Definition, col *store.Collection) (*Engine, error) {
	e := &Engine{Defs: defs, MaxSteps: 50, runs: map[string]*Run{}, col: col}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runs, err := store.Load[*Run](ctx, col, keepRuns)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Status == "running" { // 上次退出时还没跑完的运行无法续上，标记为失败，避免一直显示“运行中”
			r.Status, r.Error = "failed", "服务重启，运行被中断"
			_ = col.Put(ctx, r.ID, r)
		}
		e.runs[r.ID] = r
	}
	return e, nil
}

// List 返回工作流定义。
func (e *Engine) List() []Definition {
	out := make([]Definition, 0, len(e.Defs))
	for _, d := range e.Defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Runs 返回最近的运行记录。
func (e *Engine) Runs(limit int) []Run {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Run, 0, len(e.runs))
	for _, r := range e.runs {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Get 返回一次运行。
func (e *Engine) Get(id string) (Run, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.runs[id]
	if !ok {
		return Run{}, false
	}
	return *r, true
}

// persistLocked 保存一次运行，并在内存里只保留最近的 keepRuns 条。
func (e *Engine) persistLocked(r *Run) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.col.Put(ctx, r.ID, r); err != nil {
		slog.Error("保存工作流运行记录失败", "run", r.ID, "err", err)
	}
	if len(e.runs) <= keepRuns {
		return
	}
	runs := make([]*Run, 0, len(e.runs))
	for _, x := range e.runs {
		runs = append(runs, x)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
	for _, old := range runs[keepRuns:] {
		delete(e.runs, old.ID)
	}
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "wf_" + hex.EncodeToString(b)
}

// Start 启动一次运行，同步执行到结束或遇到审批节点。
func (e *Engine) Start(ctx context.Context, workflowID string, inputs map[string]string, triggerBy string) (Run, error) {
	d, ok := e.Defs[workflowID]
	if !ok {
		return Run{}, ErrNotFound
	}
	if inputs == nil {
		inputs = map[string]string{}
	}
	for _, in := range d.Inputs {
		if strings.TrimSpace(inputs[in.Name]) == "" {
			if in.Default != "" {
				inputs[in.Name] = in.Default
			} else if in.Required {
				return Run{}, fmt.Errorf("缺少输入 %s（%s）", in.Name, in.Description)
			}
		}
	}
	if triggerBy == "" {
		triggerBy = "manual"
	}
	run := &Run{ID: newID(), Workflow: d.ID, Status: "running", Inputs: inputs, Trigger: triggerBy, CreatedAt: time.Now().UTC(), Current: d.Steps[0].ID, outputs: map[string]any{}}
	e.publish(run)
	e.execute(ctx, d, run)
	return e.publish(run), nil
}

// Approve 处理审批：approve=true 继续执行，false 结束运行。
func (e *Engine) Approve(ctx context.Context, runID string, approve bool, note string) (Run, error) {
	e.mu.Lock()
	published, ok := e.runs[runID]
	if !ok {
		e.mu.Unlock()
		return Run{}, ErrNotFound
	}
	if published.Status != "waiting_approval" || len(published.Steps) == 0 {
		e.mu.Unlock()
		return Run{}, errors.New("该运行当前不在等待审批")
	}
	// 在锁内改状态，防止重复审批
	published.Status = "running"
	run := copyRun(published)
	e.mu.Unlock()
	d, ok := e.Defs[run.Workflow]
	if !ok {
		return Run{}, ErrNotFound
	}
	run.rebuildOutputs()
	last := &run.Steps[len(run.Steps)-1]
	if !approve {
		last.Status = "rejected"
		last.Error = "审批未通过" + note
		e.finish(run, "rejected", "审批未通过")
		return e.publish(run), nil
	}
	step := d.Steps[indexOf(d, last.ID)]
	run.Status = "running"
	if step.Type == "tool" {
		// 审批通过后才真正执行写操作
		run.Steps = run.Steps[:len(run.Steps)-1]
		e.runTool(ctx, d, run, step, true)
	} else {
		last.Status = "succeeded"
		last.Output = map[string]any{"approved": true, "note": note}
		run.outputs[step.ID] = last.Output
		run.Current = nextOf(d, step)
	}
	if run.Status == "running" {
		e.execute(ctx, d, run)
	}
	return e.publish(run), nil
}

func (r *Run) rebuildOutputs() {
	r.outputs = map[string]any{}
	for _, s := range r.Steps {
		if s.Status == "succeeded" {
			r.outputs[s.ID] = s.Output
		}
	}
}

func copyRun(r *Run) *Run {
	c := *r
	c.Steps = append([]StepResult(nil), r.Steps...)
	c.Inputs = map[string]string{}
	for k, v := range r.Inputs {
		c.Inputs[k] = v
	}
	c.outputs = nil
	return &c
}

// publish 把执行中的运行复制一份放进共享表：执行过程只改自己的副本，读取方拿到的是快照，避免数据竞争。
func (e *Engine) publish(r *Run) Run {
	c := copyRun(r)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs[r.ID] = c
	e.persistLocked(c)
	return *c
}

func indexOf(d Definition, id string) int {
	for i, s := range d.Steps {
		if s.ID == id {
			return i
		}
	}
	return -1
}

func nextOf(d Definition, s Step) string {
	if s.Next != "" {
		return s.Next
	}
	i := indexOf(d, s.ID)
	if i+1 < len(d.Steps) {
		return d.Steps[i+1].ID
	}
	return "end"
}

func (e *Engine) execute(ctx context.Context, d Definition, run *Run) {
	for count := 0; run.Status == "running"; count++ {
		if run.Current == "" || run.Current == "end" {
			out := any(nil)
			if d.Output != "" {
				out = e.resolve(d.Output, run)
			}
			run.Output = out
			e.finish(run, "succeeded", "")
			return
		}
		if count >= e.MaxSteps {
			e.finish(run, "failed", "步骤数超过上限，可能存在循环跳转")
			return
		}
		i := indexOf(d, run.Current)
		if i < 0 {
			e.finish(run, "failed", "步骤不存在: "+run.Current)
			return
		}
		step := d.Steps[i]
		if err := ctx.Err(); err != nil {
			e.finish(run, "failed", err.Error())
			return
		}
		if count > 0 {
			e.publish(run)
		}
		switch step.Type {
		case "tool":
			e.runTool(ctx, d, run, step, step.AutoApprove)
		case "condition":
			e.runCondition(d, run, step)
		case "approval":
			msg := asString(e.resolve(step.Message, run))
			e.wait(run, StepResult{ID: step.ID, Name: step.Name, Type: step.Type, Status: "waiting_approval", Input: msg, StartedAt: time.Now().UTC()}, msg)
		default:
			e.runSimple(ctx, d, run, step)
		}
	}
}

func (e *Engine) wait(run *Run, res StepResult, msg string) {
	run.Steps = append(run.Steps, res)
	run.Status = "waiting_approval"
	run.Approval = msg
	e.record(run)
}

func (e *Engine) runTool(ctx context.Context, d Definition, run *Run, step Step, approved bool) {
	start := time.Now()
	res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, StartedAt: start.UTC()}
	tool, ok := e.Tools.Get(step.Tool)
	if !ok {
		e.stepFailed(d, run, step, res, fmt.Errorf("工具 %s 不存在", step.Tool))
		return
	}
	args, _ := e.resolveAny(step.Args, run).(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	res.Input = args
	if tool.Risk.NeedsConfirm() && !approved {
		b, _ := json.Marshal(args)
		msg := fmt.Sprintf("步骤「%s」将调用写操作 %s：%s", firstNonEmpty(step.Name, step.ID), step.Tool, string(b))
		res.Status = "waiting_approval"
		e.wait(run, res, msg)
		return
	}
	raw, _ := json.Marshal(args)
	if _, err := tools.ParseArgs(tool, string(raw)); err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	out, err := tool.Run(ctx, args)
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	e.stepDone(d, run, step, res, normalizeJSON(out))
}

func (e *Engine) runCondition(d Definition, run *Run, step Step) {
	expr := asString(e.resolve(step.If, run))
	ok := evalCondition(expr)
	res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, Status: "succeeded", Input: expr, Output: map[string]any{"result": ok}, StartedAt: time.Now().UTC()}
	run.Steps = append(run.Steps, res)
	run.outputs[step.ID] = res.Output
	if ok {
		run.Current = step.Then
	} else if step.Else != "" {
		run.Current = step.Else
	} else {
		run.Current = nextOf(d, step)
	}
}

func (e *Engine) runSimple(ctx context.Context, d Definition, run *Run, step Step) {
	start := time.Now()
	res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, StartedAt: start.UTC()}
	var out any
	var err error
	switch step.Type {
	case "retrieve":
		q := asString(e.resolve(step.Query, run))
		res.Input = q
		var hits []rag.Hit
		hits, err = e.KB.Search(ctx, q, rag.SearchOptions{TopK: max(step.TopK, 3)})
		out = normalizeJSON(map[string]any{"hits": hits, "text": hitsText(hits)})
	case "llm":
		vars := map[string]string{}
		for k, v := range step.Vars {
			vars[k] = asString(e.resolveAny(v, run))
		}
		res.Input = vars
		var system, user string
		system, user, err = e.Prompts.Render(step.Prompt, "", vars)
		if err == nil {
			var resp llm.Response
			resp, err = e.Model.Chat(ctx, llm.Request{Messages: []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: user}}, JSON: step.JSON, Temperature: 0.2}, nil)
			if err == nil {
				out = resp.Content
				if step.JSON {
					var obj map[string]any
					if jerr := json.Unmarshal([]byte(extractJSON(resp.Content)), &obj); jerr != nil {
						err = fmt.Errorf("模型没有返回合法 JSON: %s", truncate(resp.Content, 200))
					} else {
						out = obj
					}
				}
			}
		}
	case "agent":
		if e.Agent == nil {
			err = errors.New("未配置智能体运行时")
			break
		}
		q := asString(e.resolve(step.Question, run))
		res.Input = q
		var r *agent.Run
		r, err = e.Agent.Chat(ctx, agent.Input{Agent: step.Agent, Question: q, DryRunWrites: true, Kind: "workflow"}, nil)
		if err == nil {
			out = map[string]any{"answer": r.Answer, "tools": r.ToolsUsed}
		}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	e.stepDone(d, run, step, res, out)
}

func (e *Engine) stepDone(d Definition, run *Run, step Step, res StepResult, out any) {
	res.Status, res.Output = "succeeded", out
	run.Steps = append(run.Steps, res)
	run.outputs[step.ID] = out
	run.Current = nextOf(d, step)
}

func (e *Engine) stepFailed(d Definition, run *Run, step Step, res StepResult, err error) {
	res.Status, res.Error = "failed", err.Error()
	run.Steps = append(run.Steps, res)
	if step.ContinueOnError {
		run.outputs[step.ID] = map[string]any{"error": err.Error()}
		run.Current = nextOf(d, step)
		return
	}
	e.finish(run, "failed", fmt.Sprintf("步骤 %s 失败: %v", step.ID, err))
}

func (e *Engine) finish(run *Run, status, errText string) {
	now := time.Now().UTC()
	run.Status, run.Error, run.FinishedAt, run.Current, run.Approval = status, errText, &now, "", ""
	e.record(run)
}

// record 把工作流运行也写入 trace，统一在“运行记录”里查看。
func (e *Engine) record(run *Run) {
	if e.Traces == nil {
		return
	}
	rec := trace.Record{ID: run.ID, Kind: "workflow", Agent: run.Workflow, Status: run.Status, Error: run.Error, StartedAt: run.CreatedAt, Model: modelName(e.Model)}
	b, _ := json.Marshal(run.Inputs)
	rec.Question = string(b)
	if run.Output != nil {
		rec.Answer = truncate(asString(run.Output), 2000)
	}
	for _, s := range run.Steps {
		st := trace.Step{Type: s.Type, Name: firstNonEmpty(s.Name, s.ID), Error: s.Error, DurationMS: s.DurationMS}
		if s.Output != nil {
			st.Output = truncate(asString(s.Output), 500)
		}
		rec.Steps = append(rec.Steps, st)
		rec.DurationMS += s.DurationMS
	}
	_ = e.Traces.Save(rec)
}

func modelName(m llm.ChatModel) string {
	if m == nil {
		return ""
	}
	return m.Name()
}

// ---- 模板与表达式 ----

var reTpl = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.\-]+)\s*\}\}`)

// resolve 渲染模板：字符串恰好是一个 {{路径}} 时返回原始类型（对象、数组），否则做字符串插值。
func (e *Engine) resolve(tpl string, run *Run) any {
	if m := reTpl.FindStringSubmatch(strings.TrimSpace(tpl)); m != nil && m[0] == strings.TrimSpace(tpl) {
		return lookup(m[1], run)
	}
	return reTpl.ReplaceAllStringFunc(tpl, func(s string) string {
		return asString(lookup(reTpl.FindStringSubmatch(s)[1], run))
	})
}

func (e *Engine) resolveAny(v any, run *Run) any {
	switch x := v.(type) {
	case string:
		return e.resolve(x, run)
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			out[k] = e.resolveAny(val, run)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = e.resolveAny(val, run)
		}
		return out
	}
	return v
}

func lookup(path string, run *Run) any {
	parts := strings.Split(path, ".")
	var cur any
	switch parts[0] {
	case "inputs":
		if len(parts) < 2 {
			return run.Inputs
		}
		cur = run.Inputs[parts[1]]
		parts = parts[2:]
	case "steps":
		if len(parts) < 2 {
			return nil
		}
		cur = run.outputs[parts[1]]
		parts = parts[2:]
	case "now":
		return time.Now().Format("2006-01-02 15:04")
	case "today":
		return time.Now().Format("2006-01-02")
	default:
		return nil
	}
	for _, p := range parts {
		switch x := cur.(type) {
		case map[string]any:
			cur = x[p]
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			cur = x[i]
		default:
			return nil
		}
	}
	return cur
}

func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var reCond = regexp.MustCompile(`^(.*?)\s*(==|!=|>=|<=|>|<|contains)\s*(.*)$`)

// evalCondition 支持 a == b、a != b、a contains b、数值比较；单个值按“非空且不是 false/0”为真。
func evalCondition(expr string) bool {
	expr = strings.TrimSpace(expr)
	m := reCond.FindStringSubmatch(expr)
	if m == nil {
		v := strings.ToLower(expr)
		return v != "" && v != "false" && v != "0" && v != "null"
	}
	l, op, r := strings.Trim(strings.TrimSpace(m[1]), `"'`), m[2], strings.Trim(strings.TrimSpace(m[3]), `"'`)
	lf, lerr := strconv.ParseFloat(l, 64)
	rf, rerr := strconv.ParseFloat(r, 64)
	num := lerr == nil && rerr == nil
	switch op {
	case "==":
		return strings.EqualFold(l, r)
	case "!=":
		return !strings.EqualFold(l, r)
	case "contains":
		return strings.Contains(strings.ToLower(l), strings.ToLower(r))
	case ">":
		return num && lf > rf
	case "<":
		return num && lf < rf
	case ">=":
		return num && lf >= rf
	case "<=":
		return num && lf <= rf
	}
	return false
}

func normalizeJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

func hitsText(hits []rag.Hit) string {
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "[%d] 《%s》%s\n%s\n\n", h.N, h.Title, h.Heading, h.Text)
	}
	return strings.TrimSpace(b.String())
}

// extractJSON 兼容模型把 JSON 包在 ```json 代码块里的情况。
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			return s[i : j+1]
		}
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Prune 从内存里去掉 before 之前创建的运行记录（持久化层由数据保留任务统一清理），返回去掉的条数。
func (e *Engine) Prune(before time.Time) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for id, r := range e.runs {
		if r.CreatedAt.Before(before) {
			delete(e.runs, id)
			n++
		}
	}
	return n
}
