// Package app 读取配置并把各个模块组装起来，供 HTTP 服务和命令行共用。
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/automation"
	"github.com/wangzhipen/Dapeng-Agent/internal/bizmock"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/notify"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/settings"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// Config 来自环境变量；密钥只从环境变量读取，不写进仓库。
type Config struct {
	Addr       string
	PublicURL  string // 本服务对外地址，连接器里用 ${SELF_URL} 引用内置模拟系统
	ConfigDir  string
	DataDir    string
	AuthToken  string
	HookToken  string
	Timezone   string
	LLMMode    string // auto | mock | openai
	LLMBaseURL string
	LLMAPIKey  string
	LLMModel   string
	// 备选对话模型（可选）：主模型遇到 429/5xx/超时时自动故障转移
	LLMFallbackBaseURL string
	LLMFallbackAPIKey  string
	LLMFallbackModel   string
	EmbedBase          string
	EmbedKey           string
	EmbedModel         string
	EmbedDim           int
	// 重排服务（可选），为空表示不启用 api 重排
	RerankModel string
	RerankBase  string
	RerankKey   string
	DatabaseURL string
	BizDBURL    string
	MockBiz     bool
	MockDelay   time.Duration
	// AdminEmail / AdminPassword 用于首次启动创建管理员；密码留空时随机生成并打印一次。
	AdminEmail    string
	AdminPassword string
	// SeedSamples 为 true 时，默认空间的知识库为空就导入 knowledge/ 下的示例文档。
	SeedSamples bool
	// SecureCookie 为 true 时登录 Cookie 只走 HTTPS（生产环境放在 HTTPS 反向代理后面时打开）。
	SecureCookie bool
	// SecretKey 是加密界面里保存的 API Key、令牌用的主密钥；留空时在数据目录生成 secret.key。
	SecretKey string
	// PyAgentURL 是 LangChain / LlamaIndex 服务（agent-py）的地址，留空表示不启用。
	PyAgentURL string
	// PyServiceToken 和 agent-py 的 PY_SERVICE_TOKEN 相同，转发请求时放在 X-Service-Token 头里。
	PyServiceToken string

	// TrustProxy 为 true 时（服务放在自己的反向代理后面）从 X-Forwarded-For / X-Real-IP 取调用方 IP，用于审计和登录限流。
	TrustProxy bool

	// Ops 是运维相关配置：定时备份、数据保留、限流和监控。
	Ops OpsConfig
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// FromEnv 读取配置。
func FromEnv() Config {
	c := Config{
		Addr:        env("ADDR", "127.0.0.1:8080"),
		ConfigDir:   env("CONFIG_DIR", "."),
		DataDir:     env("DATA_DIR", "./data"),
		AuthToken:   env("AUTH_TOKEN", ""),
		HookToken:   env("HOOK_TOKEN", ""),
		Timezone:    env("TZ_NAME", "Asia/Shanghai"),
		LLMMode:     env("LLM_MODE", "auto"),
		LLMBaseURL:  env("LLM_BASE_URL", "https://api.openai.com/v1"),
		LLMAPIKey:   env("LLM_API_KEY", ""),
		LLMModel:    env("LLM_MODEL", "gpt-4o-mini"),
		EmbedModel:  env("EMBED_MODEL", "text-embedding-3-small"),
		DatabaseURL: env("DATABASE_URL", ""),
		BizDBURL:    env("BIZ_DATABASE_URL", ""),
		MockBiz:     env("MOCK_BIZ", "true") != "false",

		AdminEmail:     env("ADMIN_EMAIL", "admin@dapeng.local"),
		AdminPassword:  env("ADMIN_PASSWORD", ""),
		SeedSamples:    env("SEED_SAMPLES", "true") != "false",
		SecureCookie:   env("COOKIE_SECURE", "false") == "true",
		SecretKey:      env("SECRET_KEY", ""),
		PyAgentURL:     strings.TrimRight(env("PY_AGENT_URL", ""), "/"),
		PyServiceToken: env("PY_SERVICE_TOKEN", ""),
	}
	c.EmbedBase = env("EMBED_BASE_URL", c.LLMBaseURL)
	c.EmbedKey = env("EMBED_API_KEY", c.LLMAPIKey)
	c.LLMFallbackModel = env("LLM_FALLBACK_MODEL", "")
	c.LLMFallbackBaseURL = env("LLM_FALLBACK_BASE_URL", c.LLMBaseURL)
	c.LLMFallbackAPIKey = env("LLM_FALLBACK_API_KEY", c.LLMAPIKey)
	c.EmbedDim, _ = strconv.Atoi(env("EMBED_DIM", "1536"))
	c.RerankModel = env("RERANK_MODEL", "")
	c.RerankBase = env("RERANK_BASE_URL", "")
	c.RerankKey = env("RERANK_API_KEY", "")
	if ms, err := strconv.Atoi(env("MOCK_DELAY_MS", "15")); err == nil {
		c.MockDelay = time.Duration(ms) * time.Millisecond
	}
	c.Ops = opsFromEnv()
	c.TrustProxy = env("TRUST_PROXY", "false") == "true"
	c.PublicURL = env("PUBLIC_URL", "")
	if c.PublicURL == "" {
		host, port, err := net.SplitHostPort(c.Addr)
		if err != nil {
			host, port = "127.0.0.1", "8080"
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		c.PublicURL = "http://" + net.JoinHostPort(host, port)
	}
	return c
}

// UseMock 表示没有配置模型密钥，使用离线的 Mock 模型与本地哈希向量。
func (c Config) UseMock() bool {
	switch c.LLMMode {
	case "mock":
		return true
	case "openai":
		return false
	}
	if c.LLMAPIKey != "" {
		return false
	}
	// 本地模型（如 Ollama）不需要密钥
	if u, err := url.Parse(c.LLMBaseURL); err == nil {
		h := u.Hostname()
		if h == "localhost" || h == "127.0.0.1" || strings.HasSuffix(h, ".local") || strings.HasPrefix(h, "host.docker") {
			return false
		}
	}
	return true
}

// Runtime 是一个工作空间的运行环境：知识库、提示词版本、运行记录、智能体和工作流引擎都是独立的。
type Runtime struct {
	WS string
	// Model 是本空间用的对话模型：没有单独配置时就是平台的 App.Model（跟着平台配置变）。
	Model     *llm.Switch
	KB        *rag.KB
	Tools     *tools.Registry
	Prompts   *prompt.Store
	Traces    *trace.Store
	Agent     *agent.Agent
	Workflows *workflow.Engine
	// Notify 是本空间的通知渠道（企业微信、钉钉、飞书群机器人和 Webhook）。
	Notify  *notify.Service
	kbStore rag.Store
	kbFile  string
}

// App 是组装好的应用。
type App struct {
	Cfg Config
	Loc *time.Location
	// Model 可以在运行中替换（管理员在界面里修改模型配置后立即生效）。
	Model     *llm.Switch
	Embedder  llm.Embedder
	Store     store.Store
	Auth      *auth.Service
	Audit     *audit.Log
	Secrets   *secret.Box
	Settings  *settings.Service
	Scheduler *automation.Scheduler
	Biz       *bizmock.Server

	// 以下指向默认空间的运行环境，供命令行和测试直接使用。
	KB        *rag.KB
	Tools     *tools.Registry
	Prompts   *prompt.Store
	Traces    *trace.Store
	Agent     *agent.Agent
	Workflows *workflow.Engine

	connMu     sync.Mutex
	shared     *tools.Registry // 各空间共用的业务系统连接器工具
	sqlClose   func() error    // 业务 SQL 连接池关闭函数，热重载和退出时释放
	connStatus []ConnectorStatus
	profiles   []agent.Profile
	defs       map[string]workflow.Definition
	pg         *rag.PGStore

	ops opsState
	emb embedState

	mu       sync.Mutex
	runtimes map[string]*Runtime
	closers  []func() error
}

// Path 返回配置目录下的路径。
func (a *App) Path(parts ...string) string {
	return filepath.Join(append([]string{a.Cfg.ConfigDir}, parts...)...)
}

// New 组装应用。
func New(ctx context.Context, cfg Config) (*App, error) {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	a := &App{Cfg: cfg, Loc: loc, runtimes: map[string]*Runtime{}}
	ok := false
	defer func() {
		if !ok {
			a.Close()
		}
	}()

	// 应用数据：有 DATABASE_URL 时全部进 PostgreSQL，否则存本地文件（演示和试用）
	if cfg.DatabaseURL != "" {
		st, err := store.OpenPG(ctx, cfg.DatabaseURL)
		if err != nil {
			return nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
		}
		a.closers = append(a.closers, st.Close)
		a.Store = st
	} else {
		fs, err := store.NewFileStore(filepath.Join(cfg.DataDir, "records"))
		if err != nil {
			return nil, err
		}
		fs.Limits = map[string]int{"trace": 3000, "audit": 20000, "workflow_run": 1000}
		a.Store = fs
	}
	if a.Secrets, err = secret.Open(cfg.SecretKey, filepath.Join(cfg.DataDir, "secret.key")); err != nil {
		return nil, fmt.Errorf("加载主密钥失败: %w", err)
	}
	if a.Secrets.Source == "generated" {
		slog.Warn("未设置 SECRET_KEY，已在数据目录生成 secret.key；使用 PostgreSQL 或容器部署时请设置 SECRET_KEY，否则换机器后无法解开已保存的密钥", "file", filepath.Join(cfg.DataDir, "secret.key"))
	}
	if a.Settings, err = settings.Open(ctx, a.Store, a.Secrets); err != nil {
		return nil, err
	}

	// 模型：界面里保存过就用保存的，否则用环境变量
	m := a.ActiveModel()
	a.Model = llm.NewSwitch(a.buildPlatformChat(m))
	a.Embedder = a.startupEmbedder(ctx, m)
	if m.Provider == "mock" {
		slog.Warn("未配置模型，使用 Mock 模型和本地哈希向量（仅用于演示）；可在“平台管理 → 模型”里配置")
	}
	if cfg.DatabaseURL != "" {
		pg, err := rag.OpenPGStore(ctx, cfg.DatabaseURL, a.Embedder.Dimension())
		if err != nil {
			return nil, err
		}
		a.closers = append(a.closers, pg.Close)
		a.pg = pg
	}
	a.Audit = audit.New(a.Store)
	if a.Auth, err = auth.New(ctx, a.Store); err != nil {
		return nil, err
	}
	if cfg.AdminEmail == "" {
		cfg.AdminEmail = "admin@dapeng.local"
	}
	created, generated, err := a.Auth.Bootstrap(ctx, cfg.AdminEmail, cfg.AdminPassword)
	if err != nil {
		return nil, fmt.Errorf("初始化管理员失败: %w", err)
	}
	if created {
		if generated != "" {
			slog.Warn("已创建管理员账号，请用下面的初始密码登录并立即修改（只显示这一次）", "email", cfg.AdminEmail, "password", generated)
		} else {
			slog.Info("已创建管理员账号", "email", cfg.AdminEmail)
		}
	}

	if cfg.MockBiz {
		a.Biz = bizmock.New()
	}
	if err := a.ReloadConnectors(ctx); err != nil {
		return nil, err
	}

	if a.profiles, err = agent.LoadProfiles(a.Path("agents.yaml")); err != nil {
		return nil, err
	}
	if a.defs, err = workflow.LoadDefinitions(a.Path("workflows")); err != nil {
		return nil, err
	}

	for id, d := range a.defs {
		if d.Schedule == "" {
			continue
		}
		if _, err := automation.Parse(d.Schedule); err != nil {
			return nil, fmt.Errorf("工作流 %s: %w", id, err)
		}
	}
	// 定时任务覆盖所有工作空间：每个空间的运行环境创建时登记进来
	a.Scheduler = automation.NewScheduler(loc)

	def, err := a.Runtime(ctx, auth.DefaultWorkspace)
	if err != nil {
		return nil, err
	}
	a.KB, a.Tools, a.Prompts, a.Traces, a.Agent, a.Workflows = def.KB, def.Tools, def.Prompts, def.Traces, def.Agent, def.Workflows
	// 其它空间也提前加载，这样它们的定时流程在服务启动后就会运行
	for _, w := range a.Auth.Workspaces() {
		if w.ID == auth.DefaultWorkspace {
			continue
		}
		if _, err := a.Runtime(ctx, w.ID); err != nil {
			slog.Warn("加载工作空间失败，它的定时流程暂不运行", "workspace", w.ID, "err", err)
		}
	}
	ok = true
	return a, nil
}

// Runtime 返回某个工作空间的运行环境，第一次访问时创建。调用方需先确认空间存在且有权限。
func (a *App) Runtime(ctx context.Context, ws string) (*Runtime, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if rt, ok := a.runtimes[ws]; ok {
		return rt, nil
	}
	if _, ok := a.Auth.Workspace(ws); !ok {
		return nil, fmt.Errorf("工作空间 %s 不存在", ws)
	}
	rt := &Runtime{WS: ws}
	if a.pg != nil {
		rt.kbStore = a.pg.Scope(ws)
	} else {
		// 不同向量模型的维度不同，分文件保存，切换模型时不会混用
		rt.kbFile = filepath.Join(a.Cfg.DataDir, "workspaces", sanitize(ws), "kb-"+sanitize(a.Embedder.Name())+".json")
		mem, err := rag.NewMemoryStore(rt.kbFile)
		if err != nil {
			return nil, err
		}
		rt.kbStore = mem
	}
	var err error
	rt.Model = llm.NewSwitch(a.Model)
	if wm, err := a.Settings.WorkspaceModel(ctx, ws); err != nil {
		return nil, err
	} else if wm != nil {
		rt.Model.Set(BuildChat(*wm, a.Cfg.MockDelay))
	}
	if rt.KB, err = rag.NewKB(ctx, rt.kbStore, a.Embedder); err != nil {
		return nil, err
	}
	rt.KB.Namespace = ws
	rt.KB.AttachModel(rt.Model)
	if err := rt.KB.AttachAccess(ctx, store.Of(a.Store, "kb_access", ws)); err != nil {
		return nil, fmt.Errorf("读取知识库文档的可见范围: %w", err)
	}
	if err := rt.KB.AttachTopics(ctx, store.Of(a.Store, "kb_topics", ws)); err != nil {
		return nil, fmt.Errorf("读取知识库文档的分类: %w", err)
	}
	if err := rt.KB.Attach(ctx, store.Of(a.Store, "kb_source", ws), store.Of(a.Store, "kb_config", ws), a.RerankerFor(rt.Model)); err != nil {
		return nil, fmt.Errorf("读取知识库检索配置: %w", err)
	}
	if rt.Prompts, err = prompt.Load(a.Path("prompts"), store.Of(a.Store, "prompt", ws)); err != nil {
		return nil, err
	}
	if rt.Traces, err = trace.NewStore(store.Of(a.Store, "trace", ws), 3000); err != nil {
		return nil, err
	}
	rt.Tools = tools.NewRegistry()
	if err := tools.RegisterBuiltins(rt.Tools, rt.KB, a.Loc); err != nil {
		return nil, err
	}
	a.connMu.Lock()
	rt.Tools.SetShared(a.shared)
	a.connMu.Unlock()
	for _, p := range a.profiles {
		if _, err := rt.Prompts.Get(p.Prompt, ""); err != nil {
			return nil, fmt.Errorf("智能体 %s 引用的提示词 %s 不存在", p.ID, p.Prompt)
		}
	}
	rt.Agent = agent.New(rt.Model, rt.Tools, rt.Prompts, rt.Traces, a.profiles)
	rt.Agent.Pending = store.Of(a.Store, "agent_pending", ws) // 等待确认的写操作，重启后仍可确认
	rt.Agent.Now = func() time.Time { return time.Now().In(a.Loc) }
	if rt.Workflows, err = workflow.NewEngine(a.defs, store.Of(a.Store, "workflow_run", ws)); err != nil {
		return nil, err
	}
	rt.Workflows.Tools, rt.Workflows.KB, rt.Workflows.Model, rt.Workflows.Prompts, rt.Workflows.Agent, rt.Workflows.Traces = rt.Tools, rt.KB, rt.Model, rt.Prompts, rt.Agent, rt.Traces
	if rt.Notify, err = notify.New(ctx, ws, store.Of(a.Store, "notify_channel", ws), a.Secrets); err != nil {
		return nil, fmt.Errorf("读取通知渠道: %w", err)
	}
	rt.Workflows.OnEvent = func(event string, run workflow.Run, d workflow.Definition) {
		rt.Notify.Dispatch(event, a.workflowMessage(event, run, d))
	}
	rt.Workflows.Notify = func(ctx context.Context, channel, title, text string, run workflow.Run) error {
		d, _ := rt.Workflows.Def(run.Workflow)
		if title == "" {
			title = firstNonEmptyStr(d.Name, run.Workflow)
		}
		return rt.Notify.SendTo(ctx, channel, notify.Message{Title: title, Text: text, Link: a.workflowLink(), Workflow: run.Workflow, RunID: run.ID})
	}
	if err := rt.Workflows.AttachStore(ctx, store.Of(a.Store, "workflow_def", ws), store.Of(a.Store, "workflow_def_version", ws), store.Of(a.Store, "workflow_hook", ws)); err != nil {
		return nil, fmt.Errorf("读取工作流定义: %w", err)
	}
	if err := a.registerWorkflowTools(rt); err != nil {
		return nil, fmt.Errorf("注册工作流工具: %w", err)
	}
	rt.Agent.OnToolDone = func(tctx context.Context, toolName string, args map[string]any, result any, source string) []map[string]any {
		runs := rt.Workflows.TriggerByTool(tctx, toolName, args, result, source)
		if len(runs) == 0 {
			return nil
		}
		out := make([]map[string]any, 0, len(runs))
		for _, r := range runs {
			out = append(out, map[string]any{
				"runId":        r.RunID,
				"workflow":     r.Workflow,
				"workflowName": r.WorkflowName,
				"status":       r.Status,
			})
		}
		return out
	}
	a.runtimes[ws] = rt
	if a.Scheduler != nil {
		a.Scheduler.Register(ws, rt.Workflows)
	}
	return rt, nil
}

// ResumeWorkflows 续跑上次服务退出时还没跑完的工作流（所有已加载的工作空间）。只在服务启动时调用一次。
func (a *App) ResumeWorkflows(ctx context.Context) {
	a.mu.Lock()
	rts := make(map[string]*Runtime, len(a.runtimes))
	for ws, rt := range a.runtimes {
		rts[ws] = rt
	}
	a.mu.Unlock()
	for ws, rt := range rts {
		if r := rt.Workflows.ResumeInterrupted(ctx); r.Resumed+r.Gated+r.Failed > 0 {
			slog.Info("处理了服务重启前中断的工作流运行", "workspace", ws, "resumed", r.Resumed, "waitingApproval", r.Gated, "failed", r.Failed)
		}
	}
}

// DeleteWorkspace 删除工作空间及其全部数据（知识库、运行记录、提示词版本、审计日志）。
func (a *App) DeleteWorkspace(ctx context.Context, ws string) error {
	rt, err := a.Runtime(ctx, ws)
	if err != nil {
		return err
	}
	if err := a.Auth.DeleteWorkspace(ctx, ws); err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.runtimes, ws)
	a.mu.Unlock()
	if a.Scheduler != nil {
		a.Scheduler.Unregister(ws)
	}
	if pg, ok := rt.kbStore.(*rag.PGStore); ok {
		if err := pg.DeleteAll(ctx); err != nil {
			return err
		}
	} else if rt.kbFile != "" {
		_ = os.RemoveAll(filepath.Dir(rt.kbFile))
	}
	return a.Store.DeleteWorkspace(ctx, ws)
}

// SeedKnowledge 在默认空间知识库为空时导入 knowledge/ 下的示例文档。
func (a *App) SeedKnowledge(ctx context.Context) error {
	docs, err := a.KB.Documents(ctx)
	if err != nil {
		return err
	}
	dir := a.Path("knowledge")
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	if len(docs) > 0 {
		// 早期版本导入的示例文档没有保存原文，补上后才能重建索引
		n, err := a.KB.BackfillDir(ctx, dir)
		if n > 0 {
			slog.Info("已补存示例文档原文", "documents", n)
		}
		return err
	}
	imported, err := a.KB.IngestDir(ctx, dir)
	if err == nil {
		slog.Info("已导入示例知识库", "documents", len(imported))
	}
	return err
}

// Close 释放资源。
func (a *App) Close() {
	a.mu.Lock()
	rts := make([]*Runtime, 0, len(a.runtimes))
	for _, rt := range a.runtimes {
		rts = append(rts, rt)
	}
	a.mu.Unlock()
	for _, rt := range rts {
		if rt.Workflows != nil {
			rt.Workflows.Close()
		}
	}
	a.connMu.Lock()
	sqlClose := a.sqlClose
	a.sqlClose = nil
	a.connMu.Unlock()
	if sqlClose != nil {
		_ = sqlClose()
	}
	for i := len(a.closers) - 1; i >= 0; i-- {
		_ = a.closers[i]()
	}
	a.closers = nil
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, s)
}
