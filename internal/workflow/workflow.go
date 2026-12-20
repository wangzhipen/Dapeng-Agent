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
//   - http      调用外部 HTTP 接口；POST/PUT/PATCH/DELETE 默认暂停等人工审批，除非 auto_approve
//   - code      运行一段 JavaScript（沙箱、限时），返回值作为输出
//   - set       设置变量：把多个表达式算好放进一个对象
//   - loop      对列表里的每一项运行一个子步骤（do），汇总每项的输出
//   - end       结束流程，可指定输出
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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	// OnTool 指定工具执行成功后自动触发本工作流（例如 biz_ticket_create 自动触发工单分派）。
	OnTool       string            `yaml:"on_tool,omitempty" json:"onTool,omitempty"`
	OnToolInputs map[string]string `yaml:"on_tool_inputs,omitempty" json:"onToolInputs,omitempty"`
	// Category 是模板分类，只用于“从模板新建”时分组展示。
	Category string `yaml:"category,omitempty" json:"category,omitempty"`

	// 以下字段由服务端维护，不写在 YAML 里。
	Version   int        `yaml:"-" json:"version,omitempty"`
	UpdatedAt *time.Time `yaml:"-" json:"updatedAt,omitempty"`
	UpdatedBy string     `yaml:"-" json:"updatedBy,omitempty"`
	Note      string     `yaml:"-" json:"note,omitempty"` // 这一版的修改说明
	// Builtin 表示来自配置目录的内置流程（也是模板）；空间里保存过同名流程后以空间里的为准。
	Builtin bool `yaml:"-" json:"builtin,omitempty"`
	// Customized 表示内置流程在本空间被修改过。
	Customized bool `yaml:"-" json:"customized,omitempty"`
	Webhook    bool `yaml:"-" json:"webhook,omitempty"`
}

// Position 是步骤在画布上的位置。
type Position struct {
	X float64 `yaml:"x" json:"x"`
	Y float64 `yaml:"y" json:"y"`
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
	ID            string         `yaml:"id" json:"id"`
	Name          string         `yaml:"name" json:"name"`
	Type          string         `yaml:"type" json:"type"`
	Tool          string         `yaml:"tool,omitempty" json:"tool,omitempty"`
	Args          map[string]any `yaml:"args,omitempty" json:"args,omitempty"`
	AutoApprove   bool           `yaml:"auto_approve,omitempty" json:"autoApprove,omitempty"`
	Query         string         `yaml:"query,omitempty" json:"query,omitempty"`
	TopK          int            `yaml:"top_k,omitempty" json:"topK,omitempty"`
	Topics        []string       `yaml:"topics,omitempty" json:"topics,omitempty"`
	Mode          string         `yaml:"mode,omitempty" json:"mode,omitempty"`
	Rerank        string         `yaml:"rerank,omitempty" json:"rerank,omitempty"`
	Rewrite       string         `yaml:"rewrite,omitempty" json:"rewrite,omitempty"`
	ContextWindow int            `yaml:"context_window,omitempty" json:"contextWindow,omitempty"`
	Prompt        string         `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	PromptVersion string         `yaml:"prompt_version,omitempty" json:"promptVersion,omitempty"`
	Vars          map[string]any `yaml:"vars,omitempty" json:"vars,omitempty"`
	JSON          bool           `yaml:"json,omitempty" json:"json,omitempty"`
	Agent         string         `yaml:"agent,omitempty" json:"agent,omitempty"`
	Question      string         `yaml:"question,omitempty" json:"question,omitempty"`
	If            string         `yaml:"if,omitempty" json:"if,omitempty"`
	Then          string         `yaml:"then,omitempty" json:"then,omitempty"`
	Else          string         `yaml:"else,omitempty" json:"else,omitempty"`
	Message       string         `yaml:"message,omitempty" json:"message,omitempty"`
	// notify 节点：发到哪个通知渠道（渠道 ID）、标题；正文用 message
	Channel string `yaml:"channel,omitempty" json:"channel,omitempty"`
	Title   string `yaml:"title,omitempty" json:"title,omitempty"`
	Next    string `yaml:"next,omitempty" json:"next,omitempty"`

	// http 节点
	Method  string            `yaml:"method,omitempty" json:"method,omitempty"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Body    any               `yaml:"body,omitempty" json:"body,omitempty"`
	Timeout int               `yaml:"timeout,omitempty" json:"timeout,omitempty"` // 秒
	// code 节点
	Code string `yaml:"code,omitempty" json:"code,omitempty"`
	// loop 节点：对 items 的每一项运行 do；子步骤里用 {{item}}、{{index}} 引用当前项
	Items    string `yaml:"items,omitempty" json:"items,omitempty"`
	MaxItems int    `yaml:"max_items,omitempty" json:"maxItems,omitempty"`
	Do       *Step  `yaml:"do,omitempty" json:"do,omitempty"`
	// end 节点的输出
	Output string `yaml:"output,omitempty" json:"output,omitempty"`
	// Position 是画布上的位置，只影响显示。
	Position *Position `yaml:"position,omitempty" json:"position,omitempty"`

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
	ID       string            `json:"id"`
	Workflow string            `json:"workflow"`
	Status   string            `json:"status"` // running | waiting_approval | succeeded | failed | rejected
	Inputs   map[string]string `json:"inputs"`
	Steps    []StepResult      `json:"steps"`
	Output   any               `json:"output,omitempty"`
	Error    string            `json:"error,omitempty"`
	Trigger  string            `json:"trigger"` // manual | webhook | schedule
	Current  string            `json:"current,omitempty"`
	// Partial 是正在运行的大模型节点已经生成的文字（流式输出），步骤完成后清空。
	Partial    string     `json:"partial,omitempty"`
	Approval   string     `json:"approval,omitempty"` // 等待审批时展示的说明
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Resumed 是服务重启后自动续跑的次数，页面上据此提示。
	Resumed int `json:"resumed,omitempty"`
	// Version 是运行时使用的流程版本。
	Version int `json:"version,omitempty"`
	// Test 表示从编辑器里试运行的草稿，Definition 保存了当时的草稿，审批后按它继续。
	Test       bool        `json:"test,omitempty"`
	Definition *Definition `json:"definition,omitempty"`
	outputs    map[string]any
	scope      map[string]any // loop 子步骤里的 item / index
}

// Engine 执行工作流。
type Engine struct {
	// Defs 是当前生效的流程（内置 + 本空间保存的）。读写用 dmu 保护，外部请用 List / Def。
	Defs    map[string]Definition
	Tools   *tools.Registry
	KB      *rag.KB
	Model   llm.ChatModel
	Prompts *prompt.Store
	Agent   *agent.Agent
	Traces  *trace.Store
	// MaxSteps 防止条件跳转造成死循环。
	MaxSteps int

	// OnEvent 在运行等待审批（approval）、失败（failed）、完成（succeeded）时调用，用来推送通知。
	// 试运行和单步调试不触发。调用方不能阻塞。
	OnEvent func(event string, run Run, d Definition)
	// Notify 是 notify 节点发送消息的实现；为空时 notify 节点会失败。
	Notify func(ctx context.Context, channel, title, text string, run Run) error

	// HTTP 是 http 节点用的客户端，默认带超时和禁止访问云元数据地址。
	HTTP *http.Client

	mu   sync.Mutex
	runs map[string]*Run
	col  *store.Collection

	dmu     sync.RWMutex
	builtin map[string]Definition
	defCol  *store.Collection
	verCol  *store.Collection
	hookCol *store.Collection
	hooks   map[string]hookRecord

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
	closed   atomic.Bool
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

var (
	reDefID  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)
	reStepID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
)

// StepTypes 是支持的步骤类型。
var StepTypes = []string{"tool", "retrieve", "llm", "agent", "condition", "approval", "notify", "http", "code", "set", "loop", "end"}

// loopBodyTypes 是循环体里允许的步骤类型（不能等待审批，也不能跳转）。
var loopBodyTypes = map[string]bool{"tool": true, "retrieve": true, "llm": true, "agent": true, "http": true, "code": true, "set": true}

var httpMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// httpWrites 判断 http 节点是否会修改对方系统的数据。
func httpWrites(method string) bool {
	m := strings.ToUpper(strings.TrimSpace(method))
	return m != "" && m != "GET" && m != "HEAD"
}

// Validate 检查步骤 ID 唯一、跳转目标存在、必要字段齐全。
func Validate(d Definition) error {
	if d.ID == "" || len(d.Steps) == 0 {
		return fmt.Errorf("%w: 缺少 id 或 steps", ErrInvalid)
	}
	if !reDefID.MatchString(d.ID) {
		return fmt.Errorf("%w: 流程 id %q 只能用小写字母、数字、- 和 _，2 到 64 个字符", ErrInvalid, d.ID)
	}
	inputs := map[string]bool{}
	for _, in := range d.Inputs {
		if strings.TrimSpace(in.Name) == "" || inputs[in.Name] {
			return fmt.Errorf("%w: 输入参数名为空或重复 (%q)", ErrInvalid, in.Name)
		}
		inputs[in.Name] = true
	}
	ids := map[string]bool{}
	for _, s := range d.Steps {
		if s.ID == "" || ids[s.ID] {
			return fmt.Errorf("%w: 步骤 id 为空或重复 (%q)", ErrInvalid, s.ID)
		}
		if !reStepID.MatchString(s.ID) || s.ID == "end" {
			return fmt.Errorf("%w: 步骤 id %q 要以字母开头，只能用字母、数字、- 和 _，且不能叫 end", ErrInvalid, s.ID)
		}
		ids[s.ID] = true
	}
	target := func(name string) bool { return name == "" || name == "end" || ids[name] }
	for _, s := range d.Steps {
		if err := validateStep(s); err != nil {
			return err
		}
		for _, t := range []string{s.Next, s.Then, s.Else} {
			if !target(t) {
				return fmt.Errorf("%w: 步骤 %s 跳转到不存在的步骤 %q", ErrInvalid, s.ID, t)
			}
		}
	}
	return nil
}

func validateStep(s Step) error {
	bad := func(msg string) error { return fmt.Errorf("%w: 步骤 %s %s", ErrInvalid, s.ID, msg) }
	switch s.Type {
	case "tool":
		if s.Tool == "" {
			return bad("缺少 tool")
		}
	case "retrieve":
		if s.Query == "" {
			return bad("缺少 query")
		}
		if s.Mode != "" && s.Mode != "hybrid" && s.Mode != "vector" && s.Mode != "keyword" {
			return bad(fmt.Sprintf("的检索方式 %q 不支持", s.Mode))
		}
		if s.Rewrite != "" && s.Rewrite != rag.RewriteNone && s.Rewrite != rag.RewriteRules && s.Rewrite != rag.RewriteLLM {
			return bad(fmt.Sprintf("的查询改写方式 %q 不支持", s.Rewrite))
		}
		if s.ContextWindow < 0 || s.ContextWindow > 2 {
			return bad("的上下文窗口要在 0 到 2 之间")
		}
	case "llm":
		if s.Prompt == "" {
			return bad("缺少 prompt")
		}
	case "agent":
		if s.Question == "" {
			return bad("缺少 question")
		}
	case "condition":
		if s.If == "" || s.Then == "" {
			return bad("缺少 if/then")
		}
	case "approval", "end":
	case "notify":
		if strings.TrimSpace(s.Channel) == "" {
			return bad("缺少 channel（发到哪个通知渠道）")
		}
		if strings.TrimSpace(s.Message) == "" {
			return bad("缺少 message（消息内容）")
		}
	case "http":
		if strings.TrimSpace(s.URL) == "" {
			return bad("缺少 url")
		}
		if s.Method != "" && !httpMethods[strings.ToUpper(s.Method)] {
			return bad(fmt.Sprintf("的请求方法 %q 不支持", s.Method))
		}
		if s.Timeout < 0 || s.Timeout > 120 {
			return bad("的超时要在 0 到 120 秒之间")
		}
	case "code":
		if strings.TrimSpace(s.Code) == "" {
			return bad("缺少 code")
		}
		if err := compileCode(s.Code); err != nil {
			return bad("的代码有语法错误：" + err.Error())
		}
	case "set":
		if len(s.Vars) == 0 {
			return bad("至少要设置一个变量（vars）")
		}
	case "loop":
		if strings.TrimSpace(s.Items) == "" {
			return bad("缺少 items（要遍历的列表）")
		}
		if s.Do == nil {
			return bad("缺少 do（每一项要运行的步骤）")
		}
		if s.MaxItems < 0 || s.MaxItems > maxLoopItems {
			return bad(fmt.Sprintf("的 max_items 要在 0 到 %d 之间", maxLoopItems))
		}
		body := *s.Do
		if body.ID == "" {
			body.ID = s.ID + "_do"
		}
		if !loopBodyTypes[body.Type] {
			return bad(fmt.Sprintf("的循环体类型 %q 不支持（可用 tool、retrieve、llm、agent、http、code、set）", body.Type))
		}
		if body.Next != "" || body.Then != "" || body.Else != "" || body.Do != nil {
			return bad("的循环体不能跳转或嵌套循环")
		}
		if body.Type == "http" && httpWrites(body.Method) && !body.AutoApprove {
			return bad("的循环体会修改数据，循环里不能逐项等审批，请设置 auto_approve 或改成循环外的单个步骤")
		}
		return validateStep(body)
	case "":
		return bad("缺少类型")
	default:
		return bad(fmt.Sprintf("类型 %q 不支持", s.Type))
	}
	return nil
}

// NewEngine 创建引擎；col 非空时持久化运行记录，启动时加载最近的记录。
func NewEngine(defs map[string]Definition, col *store.Collection) (*Engine, error) {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	e := &Engine{Defs: map[string]Definition{}, builtin: map[string]Definition{}, MaxSteps: 50, runs: map[string]*Run{}, col: col, HTTP: newHTTPClient(), bgCtx: bgCtx, bgCancel: bgCancel}
	for id, d := range defs {
		d.Builtin = true
		e.Defs[id], e.builtin[id] = d, d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runs, err := store.Load[*Run](ctx, col, keepRuns)
	if err != nil {
		return nil, err
	}
	// 上次退出时还在运行的记录保持原样，由服务启动完成后调用 ResumeInterrupted 续跑。
	// 这里不能改它们：命令行工具（导入、评测等）也会创建引擎，服务可能正在执行这些运行。
	for _, r := range runs {
		e.runs[r.ID] = r
	}
	return e, nil
}

// List 返回当前生效的工作流定义。
func (e *Engine) List() []Definition {
	e.dmu.RLock()
	defer e.dmu.RUnlock()
	out := make([]Definition, 0, len(e.Defs))
	for _, d := range e.Defs {
		_, d.Webhook = e.hooks[d.ID]
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Def 返回一个流程定义。
func (e *Engine) Def(id string) (Definition, bool) {
	e.dmu.RLock()
	defer e.dmu.RUnlock()
	d, ok := e.Defs[id]
	_, d.Webhook = e.hooks[id]
	return d, ok
}

// defFor 返回一次运行对应的定义：试运行用当时的草稿，否则用当前生效的版本。
func (e *Engine) defFor(r *Run) (Definition, bool) {
	if r.Definition != nil {
		return *r.Definition, true
	}
	return e.Def(r.Workflow)
}

// Runs 返回最近的运行记录。
func (e *Engine) Runs(limit int) []Run { return e.RunsOf("", limit) }

// RunsOf 返回某个流程（workflow 为空时是全部）最近的运行记录；列表里不带草稿定义，减小体积。
func (e *Engine) RunsOf(workflow string, limit int) []Run {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Run, 0, len(e.runs))
	for _, r := range e.runs {
		if workflow != "" && r.Workflow != workflow {
			continue
		}
		c := *r
		c.Definition = nil
		out = append(out, c)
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
	return e.StartWith(ctx, workflowID, inputs, triggerBy, false)
}

// StartWith 和 Start 一样；async 为 true 时创建运行后立即返回（状态 running），在后台执行，
// 调用方用 Get 轮询每一步的进度。后台执行不随请求结束而取消，最长 AsyncTimeout。
func (e *Engine) StartWith(ctx context.Context, workflowID string, inputs map[string]string, triggerBy string, async bool) (Run, error) {
	d, ok := e.Def(workflowID)
	if !ok {
		return Run{}, ErrNotFound
	}
	return e.start(ctx, d, inputs, triggerBy, false, async)
}

// TestRun 用编辑器里还没保存的草稿试运行一次。写操作照样要审批。
func (e *Engine) TestRun(ctx context.Context, d Definition, inputs map[string]string, triggerBy string) (Run, error) {
	return e.TestRunWith(ctx, d, inputs, triggerBy, false)
}

// TestRunWith 是可以后台执行的 TestRun，见 StartWith。
func (e *Engine) TestRunWith(ctx context.Context, d Definition, inputs map[string]string, triggerBy string, async bool) (Run, error) {
	if err := Validate(d); err != nil {
		return Run{}, err
	}
	return e.start(ctx, d, inputs, triggerBy, true, async)
}

// AsyncTimeout 是后台执行一次运行的最长时间。
const AsyncTimeout = 15 * time.Minute

// background 在后台继续执行 run：脱离请求的取消信号，但保留上下文里的值（操作人、工作空间等）。
func (e *Engine) background(ctx context.Context, d Definition, run *Run, fn func(ctx context.Context)) {
	base := context.WithoutCancel(ctx)
	bg, cancel := context.WithTimeout(base, AsyncTimeout)
	var stopWatch func() bool
	if e.bgCtx != nil {
		stopWatch = context.AfterFunc(e.bgCtx, cancel)
	}
	e.bgWG.Add(1)
	go func() {
		defer e.bgWG.Done()
		if stopWatch != nil {
			defer stopWatch()
		}
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				e.finish(run, "failed", fmt.Sprintf("执行出错: %v", p))
				e.publish(run)
			}
		}()
		fn(bg)
		e.publish(run)
	}()
}

func (e *Engine) start(ctx context.Context, d Definition, inputs map[string]string, triggerBy string, test, async bool) (Run, error) {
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
	run := &Run{ID: newID(), Workflow: d.ID, Status: "running", Inputs: inputs, Trigger: triggerBy, CreatedAt: time.Now().UTC(), Current: d.Steps[0].ID, Version: d.Version, outputs: map[string]any{}}
	if test {
		run.Test = true
		snap := d
		run.Definition = &snap
	}
	snap := e.publish(run)
	if async {
		e.background(ctx, d, run, func(ctx context.Context) { e.execute(ctx, d, run) })
		return snap, nil
	}
	e.execute(ctx, d, run)
	return e.publish(run), nil
}

// Approve 处理审批：approve=true 继续执行，false 结束运行。
func (e *Engine) Approve(ctx context.Context, runID string, approve bool, note string) (Run, error) {
	return e.ApproveWith(ctx, runID, approve, note, false)
}

// ApproveWith 和 Approve 一样；async 为 true 时同意后立即返回，后续步骤在后台执行，见 StartWith。
func (e *Engine) ApproveWith(ctx context.Context, runID string, approve bool, note string, async bool) (Run, error) {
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
	d, ok := e.defFor(published)
	if !ok {
		e.mu.Unlock()
		return Run{}, ErrNotFound
	}
	// 在锁内改状态，防止重复审批
	published.Status = "running"
	run := copyRun(published)
	e.mu.Unlock()
	run.rebuildOutputs()
	last := &run.Steps[len(run.Steps)-1]
	if !approve {
		last.Status = "rejected"
		last.Error = "审批未通过" + note
		e.finish(run, "rejected", "审批未通过")
		return e.publish(run), nil
	}
	i := indexOf(d, last.ID)
	if i < 0 {
		e.finish(run, "failed", "流程已修改，等待审批的步骤 "+last.ID+" 不存在了")
		return e.publish(run), nil
	}
	step := d.Steps[i]
	run.Status = "running"
	cont := func(ctx context.Context) {
		if step.Type == "tool" || step.Type == "http" {
			// 审批通过后才真正执行写操作
			run.Steps = run.Steps[:len(run.Steps)-1]
			if step.Type == "tool" {
				e.runTool(ctx, d, run, step, true)
			} else {
				e.runHTTP(ctx, d, run, step, true)
			}
		} else {
			last.Status = "succeeded"
			last.Output = map[string]any{"approved": true, "note": note}
			run.outputs[step.ID] = last.Output
			run.Current = nextOf(d, step)
		}
		if run.Status == "running" {
			e.execute(ctx, d, run)
		}
	}
	if async {
		run.Current = step.ID
		snap := e.publish(run)
		e.background(ctx, d, run, cont)
		return snap, nil
	}
	cont(ctx)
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
	c.Steps = append([]StepResult{}, r.Steps...) // 还没有步骤时返回 [] 而不是 null，前端可以直接遍历
	c.Inputs = map[string]string{}
	for k, v := range r.Inputs {
		c.Inputs[k] = v
	}
	c.outputs, c.scope = nil, nil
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
		case "http":
			e.runHTTP(ctx, d, run, step, step.AutoApprove)
		case "loop":
			e.runLoop(ctx, d, run, step)
		case "end":
			res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, Status: "succeeded", StartedAt: time.Now().UTC()}
			if step.Output != "" {
				res.Output = e.resolve(step.Output, run)
			} else if d.Output != "" {
				res.Output = e.resolve(d.Output, run)
			}
			run.Steps = append(run.Steps, res)
			run.Output = res.Output
			e.finish(run, "succeeded", "")
			return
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
	e.emit("approval", run)
}

// emit 触发 OnEvent（试运行、单步调试不触发）。
func (e *Engine) emit(event string, run *Run) {
	if e.OnEvent == nil || run.ID == "" || run.Test {
		return
	}
	d, _ := e.defFor(run)
	e.OnEvent(event, *copyRun(run), d)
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
	norm := normalizeJSON(out)
	if !run.Test {
		e.TriggerByTool(withEventChain(ctx, d.ID), step.Tool, args, norm, "workflow:"+run.Workflow)
	}
	e.stepDone(d, run, step, res, norm)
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
	in, out, err := e.execSimple(ctx, run, step)
	res.Input = in
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	e.stepDone(d, run, step, res, out)
}

// execSimple 运行不需要审批、不会跳转的步骤，返回输入快照和输出。
func (e *Engine) execSimple(ctx context.Context, run *Run, step Step) (in any, out any, err error) {
	var res struct{ Input any }
	defer func() { in = res.Input }()
	switch step.Type {
	case "retrieve":
		q := asString(e.resolve(step.Query, run))
		res.Input = q
		var hits []rag.Hit
		hits, err = e.KB.Search(ctx, q, rag.SearchOptions{
			TopK:          max(step.TopK, 3),
			Topics:        step.Topics,
			Mode:          step.Mode,
			Rerank:        step.Rerank,
			Rewrite:       step.Rewrite,
			ContextWindow: step.ContextWindow,
		})
		out = normalizeJSON(map[string]any{"hits": hits, "text": hitsText(hits)})
	case "llm":
		vars := map[string]string{}
		for k, v := range step.Vars {
			vars[k] = asString(e.resolveAny(v, run))
		}
		res.Input = vars
		var system, user string
		system, user, err = e.Prompts.Render(step.Prompt, step.PromptVersion, vars)
		if err == nil {
			var resp llm.Response
			req := llm.Request{Messages: []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: user}}, JSON: step.JSON, Temperature: 0.2}
			resp, err = e.Model.Chat(ctx, req, e.streamTo(run, step.ID))
			if err == nil {
				out = resp.Content
				if step.JSON {
					var obj map[string]any
					if jerr := json.Unmarshal([]byte(extractJSON(resp.Content)), &obj); jerr != nil {
						// 1-shot 结构化自修复：把非法 JSON 交给模型修复一次，避免偶发格式问题中断流程
						fixReq := llm.Request{
							Messages: []llm.Message{
								{Role: "system", Content: system},
								{Role: "user", Content: user},
								{Role: "assistant", Content: resp.Content},
								{Role: "user", Content: fmt.Sprintf("上面的 JSON 解析失败（%v）。请仅输出修复后的合法 JSON 对象，不要包含 Markdown 代码块或任何说明文字。", jerr)},
							},
							JSON:        true,
							Temperature: 0,
						}
						if fixResp, ferr := e.Model.Chat(ctx, fixReq, nil); ferr == nil && json.Unmarshal([]byte(extractJSON(fixResp.Content)), &obj) == nil {
							out = obj
						} else {
							err = fmt.Errorf("模型没有返回合法 JSON: %s", truncate(resp.Content, 200))
						}
					} else {
						out = obj
					}
				}
			}
		}
	case "code":
		res.Input = step.Code
		out, err = runCode(ctx, step.Code, e.codeEnv(run))
	case "set":
		vals := map[string]any{}
		for k, v := range step.Vars {
			vals[k] = e.resolveAny(v, run)
		}
		res.Input = step.Vars
		out = normalizeJSON(vals)
	case "notify":
		title := strings.TrimSpace(asString(e.resolve(step.Title, run)))
		text := asString(e.resolve(step.Message, run))
		res.Input = map[string]any{"channel": step.Channel, "title": title, "text": truncate(text, 500)}
		if e.Notify == nil {
			err = errors.New("没有配置通知功能")
			break
		}
		if strings.TrimSpace(text) == "" {
			err = errors.New("消息内容为空")
			break
		}
		if err = e.Notify(ctx, step.Channel, title, text, *run); err == nil {
			out = map[string]any{"sent": true, "channel": step.Channel}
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
	default:
		err = fmt.Errorf("步骤类型 %s 不能单独运行", step.Type)
	}
	return
}

// streamTo 把大模型节点生成中的文字写到已发布的运行记录上（不落库），轮询运行状态的页面可以边生成边看。
// 每 300ms 最多更新一次。单步调试（没有运行 ID）时不需要。
func (e *Engine) streamTo(run *Run, stepID string) func(string) {
	if run.ID == "" {
		return nil
	}
	var buf strings.Builder
	var last time.Time
	return func(delta string) {
		buf.WriteString(delta)
		if time.Since(last) < 300*time.Millisecond {
			return
		}
		last = time.Now()
		text := buf.String()
		e.mu.Lock()
		if r, ok := e.runs[run.ID]; ok && r.Status == "running" && r.Current == stepID {
			r.Partial = text
		}
		e.mu.Unlock()
	}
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
	switch status {
	case "failed", "succeeded":
		e.emit(status, run)
	}
}

// record 把工作流运行也写入 trace，统一在“运行记录”里查看。
func (e *Engine) record(run *Run) {
	if e.Traces == nil || run.ID == "" { // 单步调试不记运行记录

		return
	}
	rec := trace.Record{ID: run.ID, Kind: "workflow", Agent: run.Workflow, Status: run.Status, Error: run.Error, StartedAt: run.CreatedAt, Model: modelName(e.Model)}
	b, _ := json.Marshal(run.Inputs)
	rec.Question = string(b)
	if run.Output != nil {
		rec.Answer = truncate(asString(run.Output), 2000)
	}
	d, _ := e.defFor(run)
	for _, s := range run.Steps {
		st := trace.Step{Type: s.Type, Name: firstNonEmpty(s.Name, s.ID), Error: s.Error, DurationMS: s.DurationMS}
		// 工具节点按工具名记，运行监控里的「工具调用统计」才能和对话里的调用合在一起；节点名放进输入里
		if s.Type == "tool" {
			if i := indexOf(d, s.ID); i >= 0 && d.Steps[i].Tool != "" {
				st.Name = d.Steps[i].Tool
				st.Input = "节点：" + firstNonEmpty(s.Name, s.ID)
			}
		}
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
	if v, ok := run.scope[parts[0]]; ok {
		cur = v
		parts = parts[1:]
		return walk(cur, parts)
	}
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
	return walk(cur, parts)
}

func walk(cur any, parts []string) any {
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
