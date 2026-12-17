// Package app 读取配置并把各个模块组装起来，供 HTTP 服务和命令行共用。
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/automation"
	"github.com/wangzhipen/Dapeng-Agent/internal/bizmock"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// Config 来自环境变量；密钥只从环境变量读取，不写进仓库。
type Config struct {
	Addr        string
	PublicURL   string // 本服务对外地址，连接器里用 ${SELF_URL} 引用内置模拟系统
	ConfigDir   string
	DataDir     string
	AuthToken   string
	HookToken   string
	Timezone    string
	LLMMode     string // auto | mock | openai
	LLMBaseURL  string
	LLMAPIKey   string
	LLMModel    string
	EmbedBase   string
	EmbedKey    string
	EmbedModel  string
	EmbedDim    int
	DatabaseURL string
	BizDBURL    string
	MockBiz     bool
	MockDelay   time.Duration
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
	}
	c.EmbedBase = env("EMBED_BASE_URL", c.LLMBaseURL)
	c.EmbedKey = env("EMBED_API_KEY", c.LLMAPIKey)
	c.EmbedDim, _ = strconv.Atoi(env("EMBED_DIM", "1536"))
	if ms, err := strconv.Atoi(env("MOCK_DELAY_MS", "15")); err == nil {
		c.MockDelay = time.Duration(ms) * time.Millisecond
	}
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

// App 是组装好的应用。
type App struct {
	Cfg        Config
	Loc        *time.Location
	Model      llm.ChatModel
	Embedder   llm.Embedder
	KB         *rag.KB
	Tools      *tools.Registry
	Prompts    *prompt.Store
	Traces     *trace.Store
	Agent      *agent.Agent
	Workflows  *workflow.Engine
	Scheduler  *automation.Scheduler
	Biz        *bizmock.Server
	Connectors []string
	closers    []func() error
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
	a := &App{Cfg: cfg, Loc: loc}
	if cfg.UseMock() {
		a.Model = &llm.Mock{Delay: cfg.MockDelay}
		a.Embedder = llm.NewHashEmbedder(512)
		slog.Warn("未配置 LLM_API_KEY，使用 Mock 模型和本地哈希向量（仅用于演示）")
	} else {
		a.Model = llm.NewOpenAI(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel, "", 0)
		if cfg.EmbedModel == "local-hash" {
			a.Embedder = llm.NewHashEmbedder(512)
		} else {
			a.Embedder = llm.NewOpenAI(cfg.EmbedBase, cfg.EmbedKey, "", cfg.EmbedModel, cfg.EmbedDim)
		}
	}

	var store rag.Store
	if cfg.DatabaseURL != "" {
		pg, err := rag.OpenPGStore(ctx, cfg.DatabaseURL, a.Embedder.Dimension())
		if err != nil {
			return nil, err
		}
		a.closers = append(a.closers, pg.Close)
		store = pg
	} else {
		// 不同向量模型的维度不同，分文件保存，切换模型时不会混用
		mem, err := rag.NewMemoryStore(filepath.Join(cfg.DataDir, "kb-"+sanitize(a.Embedder.Name())+".json"))
		if err != nil {
			return nil, err
		}
		store = mem
	}
	if a.KB, err = rag.NewKB(ctx, store, a.Embedder); err != nil {
		return nil, err
	}

	if a.Prompts, err = prompt.Load(a.Path("prompts"), filepath.Join(cfg.DataDir, "prompt-overrides.json")); err != nil {
		return nil, err
	}
	if a.Traces, err = trace.NewStore(filepath.Join(cfg.DataDir, "traces.jsonl"), 3000); err != nil {
		return nil, err
	}

	a.Tools = tools.NewRegistry()
	if err := tools.RegisterBuiltins(a.Tools, a.KB, loc); err != nil {
		return nil, err
	}
	if cfg.MockBiz {
		a.Biz = bizmock.New()
	}
	vars := map[string]string{"SELF_URL": cfg.PublicURL}
	if !cfg.MockBiz {
		vars["SELF_URL"] = ""
	}
	if _, err := os.Stat(a.Path("connectors.yaml")); err == nil {
		client := &http.Client{Timeout: 20 * time.Second}
		if a.Connectors, err = tools.LoadConnectors(a.Tools, a.Path("connectors.yaml"), vars, client); err != nil {
			return nil, err
		}
	}
	if cfg.BizDBURL != "" {
		if err := tools.RegisterSQL(a.Tools, cfg.BizDBURL, 100); err != nil {
			return nil, err
		}
		a.Connectors = append(a.Connectors, "sql")
	}

	profiles, err := agent.LoadProfiles(a.Path("agents.yaml"))
	if err != nil {
		return nil, err
	}
	for _, p := range profiles {
		if _, err := a.Prompts.Get(p.Prompt, ""); err != nil {
			return nil, fmt.Errorf("智能体 %s 引用的提示词 %s 不存在", p.ID, p.Prompt)
		}
	}
	a.Agent = agent.New(a.Model, a.Tools, a.Prompts, a.Traces, profiles)
	a.Agent.Now = func() time.Time { return time.Now().In(loc) }

	defs, err := workflow.LoadDefinitions(a.Path("workflows"))
	if err != nil {
		return nil, err
	}
	a.Workflows = workflow.NewEngine(defs, filepath.Join(cfg.DataDir, "workflow-runs.json"))
	a.Workflows.Tools, a.Workflows.KB, a.Workflows.Model, a.Workflows.Prompts, a.Workflows.Agent, a.Workflows.Traces = a.Tools, a.KB, a.Model, a.Prompts, a.Agent, a.Traces
	if a.Scheduler, err = automation.New(a.Workflows, loc); err != nil {
		return nil, err
	}
	return a, nil
}

// SeedKnowledge 在知识库为空时导入 knowledge/ 下的示例文档。
func (a *App) SeedKnowledge(ctx context.Context) error {
	docs, err := a.KB.Documents(ctx)
	if err != nil || len(docs) > 0 {
		return err
	}
	dir := a.Path("knowledge")
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	imported, err := a.KB.IngestDir(ctx, dir)
	if err == nil {
		slog.Info("已导入示例知识库", "documents", len(imported))
	}
	return err
}

// Close 释放资源。
func (a *App) Close() {
	for _, c := range a.closers {
		_ = c()
	}
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, s)
}
