package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/settings"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

// EnvModel 是环境变量里的模型配置。
func (c Config) EnvModel() settings.Model {
	if c.UseMock() {
		return settings.Model{Provider: "mock", EmbedModel: "local-hash", EmbedDim: 512}
	}
	m := settings.Model{
		Provider: "custom", BaseURL: strings.TrimRight(c.LLMBaseURL, "/"), Model: c.LLMModel, APIKey: c.LLMAPIKey,
		EmbedModel: c.EmbedModel, EmbedDim: c.EmbedDim, EmbedAPIKey: c.EmbedKey,
	}
	for name, base := range settings.Providers {
		if base != "" && base == m.BaseURL {
			m.Provider = name
		}
	}
	if c.EmbedBase != c.LLMBaseURL {
		m.EmbedBaseURL = strings.TrimRight(c.EmbedBase, "/")
	}
	if m.EmbedModel == "local-hash" {
		m.EmbedDim = 512
	}
	if c.RerankModel != "" {
		m.RerankModel, m.RerankBaseURL, m.RerankAPIKey = c.RerankModel, strings.TrimRight(c.RerankBase, "/"), c.RerankKey
	}
	return m
}

// Reranker 按重排方式返回实现：llm 用当前平台对话模型，api 用模型配置里的重排服务。
func (a *App) Reranker(mode string) (rag.Reranker, error) {
	return a.RerankerFor(a.Model)(mode)
}

// RerankerFor 为指定工作空间返回重排器工厂：llm 重排优先使用本空间自己的对话模型。
func (a *App) RerankerFor(model llm.ChatModel) func(mode string) (rag.Reranker, error) {
	return func(mode string) (rag.Reranker, error) {
		switch mode {
		case rag.RerankLLM:
			if model == nil {
				model = a.Model
			}
			return rag.LLMReranker{Model: model}, nil
		case rag.RerankAPI:
			return BuildReranker(a.ActiveModel())
		}
		return nil, fmt.Errorf("未知的重排方式 %q", mode)
	}
}

// BuildReranker 按模型配置创建 /rerank 接口的重排器。
func BuildReranker(m settings.Model) (rag.Reranker, error) {
	if m.RerankModel == "" {
		return nil, errors.New("还没有配置重排模型：在“管理 → 模型”里填写重排模型，或设置 RERANK_MODEL")
	}
	base, key := m.RerankBaseURL, m.RerankAPIKey
	if base == "" {
		base = m.BaseURL
	}
	if key == "" && m.RerankBaseURL == "" {
		key = m.APIKey
	}
	return rag.APIReranker{BaseURL: base, APIKey: key, Model: m.RerankModel}, nil
}

// ActiveModel 返回当前生效的模型配置：界面里保存过就用保存的，否则用环境变量。
func (a *App) ActiveModel() settings.Model {
	if m := a.Settings.Model(); m != nil {
		return *m
	}
	return a.Cfg.EnvModel()
}

// ModelSource 说明模型配置来自哪里：ui 或 env。
func (a *App) ModelSource() string {
	if a.Settings.Model() != nil {
		return "ui"
	}
	return "env"
}

// IsMock 表示当前用的是离线演示模型。
func (a *App) IsMock() bool { return IsMockModel(a.Model) }

// IsMockModel 判断模型（可以是层层包装的 Switch 或 Fallback）最终是不是离线演示模型。
func IsMockModel(m llm.ChatModel) bool {
	for {
		if sw, ok := m.(*llm.Switch); ok {
			m = sw.Current()
			continue
		}
		if fb, ok := m.(*llm.FallbackChatModel); ok {
			m = fb.Primary()
			continue
		}
		_, mock := m.(*llm.Mock)
		return mock
	}
}

// buildPlatformChat 创建平台对话模型；若环境变量配置了备选模型（LLM_FALLBACK_MODEL），自动包装为故障转移链。
func (a *App) buildPlatformChat(m settings.Model) llm.ChatModel {
	primary := BuildChat(m, a.Cfg.MockDelay)
	if m.Provider == "mock" || a.Cfg.LLMFallbackModel == "" {
		return primary
	}
	backup := llm.NewOpenAI(a.Cfg.LLMFallbackBaseURL, a.Cfg.LLMFallbackAPIKey, a.Cfg.LLMFallbackModel, "", 0)
	return llm.NewFallback(primary, backup)
}

// BuildChat 按配置创建对话模型。
func BuildChat(m settings.Model, mockDelay time.Duration) llm.ChatModel {
	if m.Provider == "mock" {
		return &llm.Mock{Delay: mockDelay}
	}
	return llm.NewOpenAI(m.BaseURL, m.APIKey, m.Model, "", 0)
}

// BuildEmbedder 按配置创建向量模型；真实向量模型默认加 LRU 缓存以降低重复检索的延迟和费用。
func BuildEmbedder(m settings.Model) llm.Embedder {
	if m.Provider == "mock" || m.EmbedModel == "" || m.EmbedModel == "local-hash" {
		return llm.NewHashEmbedder(512)
	}
	base, key := m.EmbedBaseURL, m.EmbedAPIKey
	if base == "" {
		base = m.BaseURL
	}
	if key == "" {
		key = m.APIKey
	}
	return llm.NewCachedEmbedder(llm.NewOpenAI(base, key, "", m.EmbedModel, m.EmbedDim), 2048)
}

// EmbedderPending 表示保存的向量模型和正在使用的不同（启动时保存的模型不可用、退回了哈希向量）。
func (a *App) EmbedderPending() bool {
	return !sameEmbedder(BuildEmbedder(a.ActiveModel()), a.CurrentEmbedder())
}

// ApplyModel 保存模型配置，对话模型立即生效。向量模型改变时先检查能不能用，
// 不能用就不保存并返回原因；能用就立即切换，并在后台重建知识库索引，不用重启。
func (a *App) ApplyModel(ctx context.Context, m settings.Model, by string) error {
	emb := BuildEmbedder(m)
	changed := !sameEmbedder(emb, a.CurrentEmbedder())
	if changed {
		if err := ProbeEmbedder(ctx, emb); err != nil {
			return fmt.Errorf("%w。没有保存，请换一个服务商支持的向量模型，或者清空向量模型改用本地哈希向量", err)
		}
	}
	if err := a.Settings.SaveModel(ctx, m, by); err != nil {
		return err
	}
	a.Model.Set(a.buildPlatformChat(m))
	if changed {
		return a.SwitchEmbedder(ctx, emb)
	}
	return nil
}

// RetryEmbedder 重新检查保存的向量模型（例如启动时网络不通退回了哈希向量），能用就切换过去。
func (a *App) RetryEmbedder(ctx context.Context) error {
	emb := BuildEmbedder(a.ActiveModel())
	if err := ProbeEmbedder(ctx, emb); err != nil {
		return err
	}
	return a.SwitchEmbedder(ctx, emb)
}

// ResetModel 删除界面保存的模型配置，回到环境变量。
func (a *App) ResetModel(ctx context.Context) error {
	if err := a.Settings.ClearModel(ctx); err != nil {
		return err
	}
	env := a.Cfg.EnvModel()
	a.Model.Set(a.buildPlatformChat(env))
	// 环境变量里的向量模型用不了时退回哈希向量，保证检索可用
	emb := BuildEmbedder(env)
	if err := ProbeEmbedder(ctx, emb); err != nil {
		slog.Error("环境变量里的向量模型不可用，改用本地哈希向量", "err", err)
		emb = llm.NewHashEmbedder(512)
	}
	return a.SwitchEmbedder(ctx, emb)
}

// ModelCheck 是“测试连接”的结果。
type ModelCheck struct {
	OK         bool   `json:"ok"`
	Reply      string `json:"reply,omitempty"`
	LatencyMS  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
	EmbedOK    bool   `json:"embedOk"`
	EmbedDim   int    `json:"embedDim,omitempty"`
	EmbedError string `json:"embedError,omitempty"`
	// 只有配置了重排模型时才测试
	RerankOK    bool   `json:"rerankOk"`
	RerankError string `json:"rerankError,omitempty"`
}

// TestModel 用给定配置发一次最小的对话请求和向量请求，确认地址、密钥和模型名都可用。
func TestModel(ctx context.Context, m settings.Model) ModelCheck {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var out ModelCheck
	chat := BuildChat(m, 0)
	if o, ok := chat.(*llm.OpenAI); ok {
		o.MaxRetries = 0
	}
	start := time.Now()
	resp, err := chat.Chat(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "请只回复：OK"}}, MaxTokens: 16}, nil)
	out.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		out.Error = err.Error()
	} else {
		out.OK, out.Reply = true, strings.TrimSpace(resp.Content)
		if len([]rune(out.Reply)) > 80 {
			out.Reply = string([]rune(out.Reply)[:80]) + "…"
		}
	}
	emb := BuildEmbedder(m)
	if o := unwrapOpenAIEmbedder(emb); o != nil {
		o.MaxRetries = 0
	}
	vecs, err := emb.Embed(ctx, []string{"连接测试"})
	switch {
	case err != nil:
		out.EmbedError = err.Error()
	case len(vecs) != 1:
		out.EmbedError = "向量接口没有返回结果"
	default:
		out.EmbedDim = len(vecs[0])
		if out.EmbedDim != emb.Dimension() {
			out.EmbedError = fmt.Sprintf("返回的向量维度是 %d，和填写的 %d 不一致", out.EmbedDim, emb.Dimension())
		} else {
			out.EmbedOK = true
		}
	}
	if m.RerankModel != "" {
		rr, err := BuildReranker(m)
		if err == nil {
			var scores []float64
			scores, err = rr.Rerank(ctx, "年假有几天", []rag.Candidate{{Text: "工作满 1 年不满 10 年的，年假 5 天。"}, {Text: "VPN 连续输错密码会被锁定。"}})
			if err == nil && len(scores) == 2 && scores[0] <= scores[1] {
				err = fmt.Errorf("重排结果不合理：相关片段 %.2f，不相关片段 %.2f", scores[0], scores[1])
			}
		}
		if err != nil {
			out.RerankError = err.Error()
		} else {
			out.RerankOK = true
		}
	}
	return out
}

// ConnectorStatus 是一个连接器的状态。
type ConnectorStatus struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"` // file：connectors.yaml；ui：在界面里添加；sql：BIZ_DATABASE_URL
	BaseURL     string   `json:"baseUrl,omitempty"`
	Disabled    bool     `json:"disabled"` // 管理员停用
	Loaded      bool     `json:"loaded"`
	Reason      string   `json:"reason,omitempty"` // 没加载的原因
	Tools       []string `json:"tools"`
	Spec        string   `json:"spec,omitempty"` // 界面添加的连接器的定义
	UpdatedAt   string   `json:"updatedAt,omitempty"`
	UpdatedBy   string   `json:"updatedBy,omitempty"`
}

// Connectors 返回已加载的连接器名称。
func (a *App) Connectors() []string {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	var out []string
	for _, c := range a.connStatus {
		if c.Loaded {
			out = append(out, c.Name)
		}
	}
	return out
}

// ConnectorStatuses 返回全部连接器的状态。
func (a *App) ConnectorStatuses() []ConnectorStatus {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return append([]ConnectorStatus(nil), a.connStatus...)
}

// lookups 返回展开连接器变量用的函数。connectors.yaml 由部署者维护，可以读进程环境变量；
// 界面添加的连接器只能用界面里定义的变量和 SELF_URL，避免把 DATABASE_URL 之类的服务配置发给外部地址。
func (a *App) lookups() (file, ui tools.Lookup) {
	self := a.Cfg.PublicURL
	if !a.Cfg.MockBiz {
		self = ""
	}
	ui = func(name string) (string, bool) {
		if name == "SELF_URL" {
			return self, true
		}
		return a.Settings.Lookup(name)
	}
	file = func(name string) (string, bool) {
		if v, ok := ui(name); ok {
			return v, true
		}
		return os.LookupEnv(name)
	}
	return file, ui
}

// ReloadConnectors 重新加载全部连接器，并替换各工作空间共用的连接器工具（不用重启）。
// 单个连接器配置有误只会让它自己不可用，不影响其他连接器。
func (a *App) ReloadConnectors(ctx context.Context) error {
	shared := tools.NewRegistry()
	var statuses []ConnectorStatus
	client := &http.Client{Timeout: 20 * time.Second}
	fileLookup, uiLookup := a.lookups()

	add := func(c tools.HTTPConnector, source string, lookup tools.Lookup) ConnectorStatus {
		st := ConnectorStatus{Name: c.Name, Description: c.Description, Source: source, Tools: []string{}}
		st.BaseURL = redactURL(strings.TrimRight(tools.Expand(c.BaseURL, lookup), "/"))
		switch {
		case a.Settings.Disabled(c.Name):
			st.Disabled, st.Reason = true, "已停用"
		case !c.IsEnabled(lookup):
			st.Reason = "未配置：" + c.Enabled + " 为空"
		default:
			names, err := c.Register(shared, lookup, client)
			if err != nil {
				st.Reason = err.Error()
				slog.Warn("连接器加载失败", "connector", c.Name, "err", err)
			} else {
				st.Loaded, st.Tools = true, names
			}
		}
		return st
	}

	seen := map[string]bool{}
	if data, err := os.ReadFile(a.Path("connectors.yaml")); err == nil {
		conns, err := tools.ParseConnectors(data)
		if err != nil {
			return fmt.Errorf("connectors.yaml: %w", err)
		}
		for _, c := range conns {
			seen[c.Name] = true
			statuses = append(statuses, add(c, "file", fileLookup))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, uc := range a.Settings.Connectors() {
		c, err := tools.ParseConnector(uc.Spec)
		st := ConnectorStatus{Name: uc.Name, Source: "ui", Tools: []string{}}
		if err == nil && seen[c.Name] {
			err = errors.New("和 connectors.yaml 里的连接器重名")
		}
		if err != nil {
			st.Reason = err.Error()
		} else {
			st = add(c, "ui", uiLookup)
		}
		st.Spec, st.UpdatedAt, st.UpdatedBy = uc.Spec, uc.UpdatedAt.Format(time.RFC3339), uc.UpdatedBy
		seen[uc.Name] = true
		statuses = append(statuses, st)
	}
	var newSQLClose func() error
	if a.Cfg.BizDBURL != "" {
		st := ConnectorStatus{Name: "sql", Description: "业务数据库（只读 SQL）", Source: "sql", Tools: []string{}}
		if a.Settings.Disabled("sql") {
			st.Disabled, st.Reason = true, "已停用"
		} else if closeFn, err := tools.RegisterSQLWithCloser(shared, a.Cfg.BizDBURL, 100); err != nil {
			st.Reason = err.Error()
		} else {
			newSQLClose = closeFn
			st.Loaded = true
			for _, t := range shared.List() {
				if t.Connector == "sql" {
					st.Tools = append(st.Tools, t.Name)
				}
			}
		}
		statuses = append(statuses, st)
	}
	sort.SliceStable(statuses, func(i, j int) bool { return statuses[i].Source == "file" && statuses[j].Source != "file" })

	a.connMu.Lock()
	oldSQLClose := a.sqlClose
	a.shared, a.connStatus, a.sqlClose = shared, statuses, newSQLClose
	a.connMu.Unlock()
	a.mu.Lock()
	for _, rt := range a.runtimes {
		rt.Tools.SetShared(shared)
	}
	a.mu.Unlock()
	if oldSQLClose != nil {
		_ = oldSQLClose()
	}
	return nil
}

// CheckConnectorSpec 检查界面提交的连接器定义：语法、名字是否冲突、能否用当前变量加载。
func (a *App) CheckConnectorSpec(spec, editing string) (tools.HTTPConnector, error) {
	c, err := tools.ParseConnector(spec)
	if err != nil {
		return c, err
	}
	if editing != "" && c.Name != editing {
		return c, errors.New("不能修改连接器名称；请新建一个再删除旧的")
	}
	for _, st := range a.ConnectorStatuses() {
		if st.Name == c.Name && st.Source != "ui" {
			return c, fmt.Errorf("名称 %s 已被 connectors.yaml 或内置连接器使用", c.Name)
		}
		if st.Name == c.Name && editing == "" {
			return c, fmt.Errorf("连接器 %s 已存在", c.Name)
		}
	}
	// 用一个临时注册表试加载：先放进内置工具和其他连接器的工具名，检查接口名是否冲突
	trial := tools.NewRegistry()
	noop := func(context.Context, map[string]any) (any, error) { return nil, nil }
	if rt, err := a.Runtime(context.Background(), "default"); err == nil {
		for _, t := range rt.Tools.List() {
			if t.Connector != c.Name {
				_ = trial.Register(&tools.Tool{Spec: llm.ToolSpec{Name: t.Name}, Run: noop})
			}
		}
	}
	_, ui := a.lookups()
	if c.IsEnabled(ui) {
		if _, err := c.Register(trial, ui, nil); err != nil {
			return c, err
		}
	}
	return c, nil
}

// ConnectorCheck 是测试连接器的结果。
type ConnectorCheck struct {
	OK        bool   `json:"ok"`
	Tool      string `json:"tool,omitempty"`
	LatencyMS int64  `json:"latencyMs"`
	Result    string `json:"result,omitempty"`
	Error     string `json:"error,omitempty"`
}

// TestConnector 调用连接器里第一个不需要参数的只读接口，确认地址和令牌可用；
// 没有这样的接口时只检查地址能否连通。
func (a *App) TestConnector(ctx context.Context, name string) (ConnectorCheck, error) {
	var st *ConnectorStatus
	for _, s := range a.ConnectorStatuses() {
		if s.Name == name {
			st = &s
			break
		}
	}
	if st == nil {
		return ConnectorCheck{}, os.ErrNotExist
	}
	if !st.Loaded {
		return ConnectorCheck{Error: "连接器没有加载：" + st.Reason}, nil
	}
	a.connMu.Lock()
	shared := a.shared
	a.connMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for _, tn := range st.Tools {
		t, ok := shared.Get(tn)
		if !ok || t.Risk != tools.RiskRead {
			continue
		}
		props, _ := t.Spec.Parameters["required"].([]string)
		if len(props) > 0 {
			continue
		}
		start := time.Now()
		res, err := t.Run(ctx, map[string]any{})
		out := ConnectorCheck{Tool: tn, LatencyMS: time.Since(start).Milliseconds()}
		if err != nil {
			out.Error = err.Error()
		} else {
			out.OK = true
			out.Result = summarize(res)
		}
		return out, nil
	}
	if st.BaseURL == "" || st.Source == "sql" {
		return ConnectorCheck{OK: true, Result: "已加载，没有可以无参数调用的只读接口"}, nil
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, st.BaseURL, nil)
	if err != nil {
		return ConnectorCheck{Error: err.Error()}, nil
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	out := ConnectorCheck{LatencyMS: time.Since(start).Milliseconds()}
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	resp.Body.Close()
	out.OK, out.Result = true, fmt.Sprintf("地址可以连通（HTTP %d）；没有可以无参数调用的只读接口，未验证令牌", resp.StatusCode)
	return out, nil
}

func summarize(v any) string {
	switch x := v.(type) {
	case []any:
		return fmt.Sprintf("返回 %d 条记录", len(x))
	case map[string]any:
		for _, k := range []string{"items", "data", "list", "results"} {
			if arr, ok := x[k].([]any); ok {
				return fmt.Sprintf("返回 %d 条记录", len(arr))
			}
		}
		return fmt.Sprintf("返回 %d 个字段", len(x))
	case string:
		if len([]rune(x)) > 60 {
			return string([]rune(x)[:60]) + "…"
		}
		return x
	}
	return "调用成功"
}

// redactURL 去掉地址里的用户名密码和查询参数（可能带令牌），只用于展示。
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.User = nil
	u.RawQuery = ""
	return u.String()
}

// ErrModelCheck 表示保存前试调用对话模型失败。
var ErrModelCheck = errors.New("对话模型调用失败")

// ApplyWorkspaceModel 设置空间自己的对话模型（m 为 nil 表示改回跟随平台）。保存前先试着调用一次，
// 调不通就不保存并返回原因；保存后本空间的对话、工作流立即改用新模型。
func (a *App) ApplyWorkspaceModel(ctx context.Context, ws string, m *settings.Model, by string) error {
	rt, err := a.Runtime(ctx, ws)
	if err != nil {
		return err
	}
	if m == nil {
		if err := a.Settings.ClearWorkspaceModel(ctx, ws); err != nil {
			return err
		}
		rt.Model.Set(a.Model)
		return nil
	}
	if m.Provider != "mock" {
		if chk := TestModel(ctx, settings.Model{Provider: m.Provider, BaseURL: m.BaseURL, Model: m.Model, APIKey: m.APIKey, EmbedModel: "local-hash"}); !chk.OK {
			return fmt.Errorf("%w，没有保存：%s", ErrModelCheck, chk.Error)
		}
	}
	if err := a.Settings.SaveWorkspaceModel(ctx, ws, *m, by); err != nil {
		return err
	}
	rt.Model.Set(BuildChat(*m, a.Cfg.MockDelay))
	return nil
}
