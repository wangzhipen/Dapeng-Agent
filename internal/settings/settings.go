// Package settings 保存在界面里修改的平台配置：模型接入、连接器变量（令牌等）、自定义连接器。
//
// 敏感值（API Key、令牌）用 secret.Box 加密后才落库，读出时只在内存里解密；
// 接口返回给界面时只给“已设置（…尾号）”这样的提示，从不返回明文。
package settings

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

const (
	kindSetting   = "setting"
	kindConnector = "connector"
	idModel       = "model"
	idVars        = "vars"
	idConnState   = "connector_state"
	idKeyCheck    = "key_check"
	keyCheckPlain = "dapeng-agent"
)

// ErrInvalid 表示输入不合法。
var ErrInvalid = errors.New("参数不合法")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Model 是模型接入配置（明文只存在内存里）。
type Model struct {
	Provider     string `json:"provider"` // openai | deepseek | dashscope | moonshot | zhipu | siliconflow | ollama | custom | mock
	BaseURL      string `json:"baseUrl"`
	Model        string `json:"model"`
	APIKey       string `json:"-"`
	EmbedModel   string `json:"embedModel"`   // local-hash 表示离线哈希向量
	EmbedBaseURL string `json:"embedBaseUrl"` // 空表示与对话模型相同
	EmbedAPIKey  string `json:"-"`            // 空表示与对话模型相同
	EmbedDim     int    `json:"embedDim"`
	// 重排服务（可选）：OpenAI 兼容的 /rerank 接口，例如 bge-reranker。地址和密钥为空时与对话模型相同。
	RerankModel   string    `json:"rerankModel,omitempty"`
	RerankBaseURL string    `json:"rerankBaseUrl,omitempty"`
	RerankAPIKey  string    `json:"-"`
	UpdatedAt     time.Time `json:"updatedAt"`
	UpdatedBy     string    `json:"updatedBy"`
}

type modelRecord struct {
	Model
	APIKeySealed       string `json:"apiKey,omitempty"`
	EmbedAPIKeySealed  string `json:"embedApiKey,omitempty"`
	RerankAPIKeySealed string `json:"rerankApiKey,omitempty"`
}

// Var 是连接器变量，例如 BIZ_API_URL、PANEL_TOKEN。
type Var struct {
	Name      string    `json:"name"`
	Value     string    `json:"-"`
	Secret    bool      `json:"secret"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy"`
}

type varRecord struct {
	Var
	Stored string `json:"value"` // secret 为 true 时是密文
}

// Connector 是在界面里添加的连接器，定义与 connectors.yaml 中的一项相同（YAML 文本）。
type Connector struct {
	Name      string    `json:"name"`
	Spec      string    `json:"spec"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy"`
}

// Service 读写平台配置。
type Service struct {
	st  store.Store
	box *secret.Box

	mu       sync.RWMutex
	model    *Model
	vars     map[string]Var
	disabled map[string]bool
	conns    map[string]Connector
}

// Open 读取已保存的配置，并确认主密钥与之前加密时用的是同一把。
func Open(ctx context.Context, st store.Store, box *secret.Box) (*Service, error) {
	s := &Service{st: st, box: box, vars: map[string]Var{}, disabled: map[string]bool{}, conns: map[string]Connector{}}
	var mr *modelRecord
	var rec modelRecord
	switch err := st.Get(ctx, kindSetting, store.Global, idModel, &rec); {
	case err == nil:
		mr = &rec
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	var vr map[string]varRecord
	if err := st.Get(ctx, kindSetting, store.Global, idVars, &vr); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	sealed := mr != nil && (mr.APIKeySealed != "" || mr.EmbedAPIKeySealed != "" || mr.RerankAPIKeySealed != "")
	for _, r := range vr {
		sealed = sealed || (r.Secret && r.Stored != "")
	}
	if err := s.checkKey(ctx, sealed); err != nil {
		return nil, err
	}
	if mr != nil {
		m := mr.Model
		var e1, e2, e3 error
		m.APIKey, e1 = box.Unseal("model.apiKey", mr.APIKeySealed)
		m.EmbedAPIKey, e2 = box.Unseal("model.embedApiKey", mr.EmbedAPIKeySealed)
		m.RerankAPIKey, e3 = box.Unseal("model.rerankApiKey", mr.RerankAPIKeySealed)
		if err := errors.Join(e1, e2, e3); err != nil {
			return nil, fmt.Errorf("读取模型配置: %w", err)
		}
		s.model = &m
	}
	for name, r := range vr {
		v := r.Var
		v.Name = name
		if r.Secret {
			p, err := box.Unseal("var."+name, r.Stored)
			if err != nil {
				return nil, fmt.Errorf("读取变量 %s: %w", name, err)
			}
			v.Value = p
		} else {
			v.Value = r.Stored
		}
		s.vars[name] = v
	}
	switch err := st.Get(ctx, kindSetting, store.Global, idConnState, &s.disabled); {
	case err == nil:
		if s.disabled == nil {
			s.disabled = map[string]bool{}
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	conns, err := store.Load[Connector](ctx, store.Of(st, kindConnector, store.Global), 0)
	if err != nil {
		return nil, err
	}
	for _, c := range conns {
		s.conns[c.Name] = c
	}
	return s, nil
}

// checkKey 保存一条校验密文，每次启动都用当前主密钥解它：换错密钥时立即报错，
// 而不是等到用到某个令牌时才发现解不开。还没有加密保存过任何值时（sealed 为 false），
// 换了主密钥不影响什么，直接改用新密钥。
func (s *Service) checkKey(ctx context.Context, sealed bool) error {
	var rec struct {
		Sealed string `json:"sealed"`
	}
	err := s.st.Get(ctx, kindSetting, store.Global, idKeyCheck, &rec)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil {
		if p, err := s.box.Unseal(idKeyCheck, rec.Sealed); err == nil && p == keyCheckPlain {
			return nil
		}
		if sealed {
			return errors.New("主密钥与之前保存配置时用的不一致：请设置原来的 SECRET_KEY（或恢复数据目录里的 secret.key）后再启动")
		}
	}
	sealedCheck, err := s.box.Seal(idKeyCheck, keyCheckPlain)
	if err != nil {
		return err
	}
	rec.Sealed = sealedCheck
	return s.st.Put(ctx, kindSetting, store.Global, idKeyCheck, rec)
}

// Model 返回界面保存的模型配置；没有保存过时返回 nil（使用环境变量）。
func (s *Service) Model() *Model {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.model == nil {
		return nil
	}
	m := *s.model
	return &m
}

// Providers 是常见的 OpenAI 兼容服务。
var Providers = map[string]string{
	"openai":      "https://api.openai.com/v1",
	"deepseek":    "https://api.deepseek.com/v1",
	"dashscope":   "https://dashscope.aliyuncs.com/compatible-mode/v1",
	"moonshot":    "https://api.moonshot.cn/v1",
	"zhipu":       "https://open.bigmodel.cn/api/paas/v4",
	"siliconflow": "https://api.siliconflow.cn/v1",
	"ollama":      "http://127.0.0.1:11434/v1",
	"custom":      "",
	"mock":        "",
}

// ModelInput 是保存模型配置的请求。APIKey / EmbedAPIKey 为 nil 表示保持原值，空字符串表示清除。
type ModelInput struct {
	Provider      string  `json:"provider"`
	BaseURL       string  `json:"baseUrl"`
	Model         string  `json:"model"`
	APIKey        *string `json:"apiKey"`
	EmbedModel    string  `json:"embedModel"`
	EmbedBaseURL  string  `json:"embedBaseUrl"`
	EmbedAPIKey   *string `json:"embedApiKey"`
	EmbedDim      int     `json:"embedDim"`
	RerankModel   string  `json:"rerankModel"`
	RerankBaseURL string  `json:"rerankBaseUrl"`
	RerankAPIKey  *string `json:"rerankApiKey"`
}

// Resolve 把输入和已有配置合并成完整配置并检查（不保存），供保存和“测试连接”共用。
// fallback 是没有保存过时用来补全密钥的当前配置（通常来自环境变量）。
func (s *Service) Resolve(in ModelInput, fallback Model) (Model, error) {
	cur := s.Model()
	if cur == nil {
		cur = &fallback
	}
	m := Model{
		Provider:      strings.TrimSpace(in.Provider),
		BaseURL:       strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		Model:         strings.TrimSpace(in.Model),
		EmbedModel:    strings.TrimSpace(in.EmbedModel),
		EmbedBaseURL:  strings.TrimRight(strings.TrimSpace(in.EmbedBaseURL), "/"),
		EmbedDim:      in.EmbedDim,
		APIKey:        cur.APIKey,
		EmbedAPIKey:   cur.EmbedAPIKey,
		RerankModel:   strings.TrimSpace(in.RerankModel),
		RerankBaseURL: strings.TrimRight(strings.TrimSpace(in.RerankBaseURL), "/"),
		RerankAPIKey:  cur.RerankAPIKey,
	}
	if in.APIKey != nil {
		m.APIKey = strings.TrimSpace(*in.APIKey)
	}
	if in.EmbedAPIKey != nil {
		m.EmbedAPIKey = strings.TrimSpace(*in.EmbedAPIKey)
	}
	if in.RerankAPIKey != nil {
		m.RerankAPIKey = strings.TrimSpace(*in.RerankAPIKey)
	}
	def, ok := Providers[m.Provider]
	if !ok {
		return m, invalid("不支持的模型服务 %q", m.Provider)
	}
	if m.Provider == "mock" {
		return Model{Provider: "mock", EmbedModel: "local-hash", EmbedDim: 512}, nil
	}
	if m.BaseURL == "" {
		m.BaseURL = def
	}
	if err := checkURL(m.BaseURL); err != nil {
		return m, invalid("接口地址: %v", err)
	}
	if m.Model == "" {
		return m, invalid("请填写对话模型名称")
	}
	if m.APIKey == "" && m.Provider != "ollama" && !isLocal(m.BaseURL) {
		return m, invalid("请填写 API Key")
	}
	if m.EmbedModel == "" {
		m.EmbedModel = "local-hash"
	}
	if m.EmbedModel == "local-hash" {
		m.EmbedBaseURL, m.EmbedAPIKey, m.EmbedDim = "", "", 512
	} else {
		if m.EmbedBaseURL != "" {
			if err := checkURL(m.EmbedBaseURL); err != nil {
				return m, invalid("向量接口地址: %v", err)
			}
		}
		if m.EmbedDim <= 0 || m.EmbedDim > 8192 {
			return m, invalid("向量维度应在 1 到 8192 之间")
		}
	}
	if m.RerankModel == "" {
		m.RerankBaseURL, m.RerankAPIKey = "", ""
	} else if m.RerankBaseURL != "" {
		if err := checkURL(m.RerankBaseURL); err != nil {
			return m, invalid("重排接口地址: %v", err)
		}
	}
	return m, nil
}

// SaveModel 保存模型配置。
func (s *Service) SaveModel(ctx context.Context, m Model, by string) error {
	m.UpdatedAt, m.UpdatedBy = time.Now().UTC(), by
	rec := modelRecord{Model: m}
	var err error
	if rec.APIKeySealed, err = s.box.Seal("model.apiKey", m.APIKey); err != nil {
		return err
	}
	if rec.EmbedAPIKeySealed, err = s.box.Seal("model.embedApiKey", m.EmbedAPIKey); err != nil {
		return err
	}
	if rec.RerankAPIKeySealed, err = s.box.Seal("model.rerankApiKey", m.RerankAPIKey); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.st.Put(ctx, kindSetting, store.Global, idModel, rec); err != nil {
		return err
	}
	s.model = &m
	return nil
}

// ClearModel 删除界面保存的模型配置，回到环境变量。
func (s *Service) ClearModel(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.st.Delete(ctx, kindSetting, store.Global, idModel); err != nil {
		return err
	}
	s.model = nil
	return nil
}

var reVarName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// Vars 返回全部变量（含明文，仅供内部展开连接器配置使用）。
func (s *Service) Vars() []Var {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Var, 0, len(s.vars))
	for _, v := range s.vars {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lookup 返回变量值。
func (s *Service) Lookup(name string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.vars[name]
	return v.Value, ok
}

// SetVar 新增或修改变量。value 为 nil 时保留原来的值，只改是否加密保存。
func (s *Service) SetVar(ctx context.Context, name string, value *string, isSecret bool, by string) error {
	name = strings.TrimSpace(name)
	if !reVarName.MatchString(name) {
		return invalid("变量名只能用大写字母、数字和下划线，并以字母开头")
	}
	if name == "SELF_URL" {
		return invalid("SELF_URL 是内置变量，不能修改")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.vars[name]
	v := Var{Name: name, Secret: isSecret, UpdatedAt: time.Now().UTC(), UpdatedBy: by}
	switch {
	case value != nil:
		v.Value = *value
	case exists:
		v.Value = old.Value
	default:
		return invalid("请填写变量值")
	}
	next := make(map[string]Var, len(s.vars)+1)
	for k, x := range s.vars {
		next[k] = x
	}
	next[name] = v
	if err := s.saveVars(ctx, next); err != nil {
		return err
	}
	s.vars = next
	return nil
}

// DeleteVar 删除变量。
func (s *Service) DeleteVar(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.vars[name]; !ok {
		return store.ErrNotFound
	}
	next := make(map[string]Var, len(s.vars))
	for k, x := range s.vars {
		if k != name {
			next[k] = x
		}
	}
	if err := s.saveVars(ctx, next); err != nil {
		return err
	}
	s.vars = next
	return nil
}

func (s *Service) saveVars(ctx context.Context, vars map[string]Var) error {
	rec := make(map[string]varRecord, len(vars))
	for name, v := range vars {
		r := varRecord{Var: v, Stored: v.Value}
		if v.Secret {
			sealed, err := s.box.Seal("var."+name, v.Value)
			if err != nil {
				return err
			}
			r.Stored = sealed
		}
		rec[name] = r
	}
	return s.st.Put(ctx, kindSetting, store.Global, idVars, rec)
}

// Disabled 表示连接器是否被管理员停用。
func (s *Service) Disabled(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.disabled[name]
}

// SetDisabled 启用或停用连接器。
func (s *Service) SetDisabled(ctx context.Context, name string, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := map[string]bool{}
	for k, v := range s.disabled {
		if v && k != name {
			next[k] = true
		}
	}
	if disabled {
		next[name] = true
	}
	if err := s.st.Put(ctx, kindSetting, store.Global, idConnState, next); err != nil {
		return err
	}
	s.disabled = next
	return nil
}

// Connectors 返回界面添加的连接器。
func (s *Service) Connectors() []Connector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Connector, 0, len(s.conns))
	for _, c := range s.conns {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SaveConnector 保存界面添加的连接器（调用方先检查定义能否加载）。
func (s *Service) SaveConnector(ctx context.Context, c Connector, by string) error {
	c.UpdatedAt, c.UpdatedBy = time.Now().UTC(), by
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.st.Put(ctx, kindConnector, store.Global, c.Name, c); err != nil {
		return err
	}
	s.conns[c.Name] = c
	return nil
}

// DeleteConnector 删除界面添加的连接器。
func (s *Service) DeleteConnector(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conns[name]; !ok {
		return store.ErrNotFound
	}
	if err := s.st.Delete(ctx, kindConnector, store.Global, name); err != nil {
		return err
	}
	delete(s.conns, name)
	return nil
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q 不是合法的 http(s) 地址", s)
	}
	if u.User != nil {
		return errors.New("地址里不要带用户名密码，请放在 API Key 里")
	}
	return nil
}

func isLocal(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || strings.HasSuffix(h, ".local") || strings.HasPrefix(h, "host.docker")
}
