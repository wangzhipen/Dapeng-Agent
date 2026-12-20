package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// ConnectorsFile 是 connectors.yaml 的结构：用配置声明业务系统的 REST 接口，
// 不写代码就能让智能体调用 OA、工单、CRM、ERP、Server-Planel 面板等内部系统。
type ConnectorsFile struct {
	Connectors []HTTPConnector `yaml:"connectors"`
}

// HTTPConnector 是一个业务系统。
type HTTPConnector struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	BaseURL     string            `yaml:"base_url"`
	Headers     map[string]string `yaml:"headers"`
	// Enabled 为空字符串表示启用；也可以写 ${PANEL_URL} 这类变量，变量为空时整个连接器不加载。
	Enabled string         `yaml:"enabled"`
	Timeout string         `yaml:"timeout"`
	Tools   []HTTPToolSpec `yaml:"tools"`
}

// HTTPToolSpec 是连接器里的一个接口。
type HTTPToolSpec struct {
	Name        string               `yaml:"name"`
	Description string               `yaml:"description"`
	Method      string               `yaml:"method"`
	Path        string               `yaml:"path"` // 支持 {param} 路径参数
	Risk        Risk                 `yaml:"risk"`
	Params      map[string]ParamSpec `yaml:"params"`
	// Query 列出作为查询字符串的参数；其余非路径参数在 POST/PUT/PATCH 时放进 JSON body。
	Query []string `yaml:"query"`
	// Pick 只保留响应 JSON 中的这些字段，减少 token。
	Pick []string `yaml:"pick"`
	// Dedupe 让写操作在请用户确认前先查重，见 DedupeSpec。
	Dedupe *DedupeSpec `yaml:"dedupe"`
}

// ParamSpec 是参数定义。
type ParamSpec struct {
	Type        string   `yaml:"type"`
	Description string   `yaml:"description"`
	Required    bool     `yaml:"required"`
	Enum        []string `yaml:"enum"`
}

var reEnv = regexp.MustCompile(`\$\{([A-Z0-9_]+)(?::-([^${}]*))?\}`)

// Lookup 返回变量值；第二个返回值为 false 表示没有这个变量。
type Lookup func(name string) (string, bool)

// ExpandEnv 展开 ${VAR} 与 ${VAR:-默认值}（默认值里可以再嵌套变量），密钥只放环境变量，不写进配置文件。
// extra 里的变量优先，其次是进程环境变量。
func ExpandEnv(s string, extra map[string]string) string {
	return Expand(s, func(name string) (string, bool) {
		if v, ok := extra[name]; ok {
			return v, true
		}
		return os.LookupEnv(name)
	})
}

// Expand 用 lookup 展开 ${VAR} 与 ${VAR:-默认值}。
func Expand(s string, lookup Lookup) string {
	for i := 0; i < 8; i++ {
		next := reEnv.ReplaceAllStringFunc(s, func(m string) string {
			g := reEnv.FindStringSubmatch(m)
			v, _ := lookup(g[1])
			if v == "" {
				return g[2]
			}
			return v
		})
		if next == s {
			break
		}
		s = next
	}
	return s
}

// ParseConnectors 解析 connectors.yaml 的内容。
func ParseConnectors(data []byte) ([]HTTPConnector, error) {
	var file ConnectorsFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	return file.Connectors, nil
}

var reConnName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ParseConnector 解析单个连接器的定义（与 connectors.yaml 中 connectors 下的一项相同），并做基本检查。
func ParseConnector(spec string) (HTTPConnector, error) {
	var c HTTPConnector
	dec := yaml.NewDecoder(strings.NewReader(spec))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("连接器定义不是合法的 YAML: %w", err)
	}
	if !reConnName.MatchString(c.Name) {
		return c, errors.New("name 只能用小写字母、数字和下划线，并以字母开头（最多 32 个字符）")
	}
	if strings.TrimSpace(c.BaseURL) == "" {
		return c, errors.New("缺少 base_url")
	}
	if len(c.Tools) == 0 {
		return c, errors.New("至少要声明一个接口（tools）")
	}
	seen := map[string]bool{}
	for _, t := range c.Tools {
		if t.Name == "" || t.Path == "" {
			return c, errors.New("每个接口都要有 name 和 path")
		}
		if seen[t.Name] {
			return c, fmt.Errorf("接口 %s 重复", t.Name)
		}
		seen[t.Name] = true
		switch t.Risk {
		case "", RiskRead, RiskWrite, RiskDanger:
		default:
			return c, fmt.Errorf("接口 %s 的 risk 只能是 read、write 或 danger", t.Name)
		}
		switch strings.ToUpper(t.Method) {
		case "", http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			return c, fmt.Errorf("接口 %s 的 method 不支持", t.Name)
		}
	}
	return c, nil
}

// IsEnabled 判断连接器的 enabled 条件是否满足。
func (c HTTPConnector) IsEnabled(lookup Lookup) bool {
	return c.Enabled == "" || strings.TrimSpace(Expand(c.Enabled, lookup)) != ""
}

// Register 展开变量并把连接器的接口注册为工具，返回注册的工具名。
func (c HTTPConnector) Register(r *Registry, lookup Lookup, client *http.Client) ([]string, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	base := strings.TrimRight(Expand(c.BaseURL, lookup), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("连接器 %s 的 base_url 不合法: %q", c.Name, base)
	}
	headers := map[string]string{}
	for k, v := range c.Headers {
		if val := Expand(v, lookup); strings.TrimSpace(strings.TrimPrefix(val, "Bearer")) != "" {
			headers[k] = val
		}
	}
	timeout := 20 * time.Second
	if d, err := time.ParseDuration(c.Timeout); err == nil && d > 0 {
		timeout = d
	}
	var built []*Tool
	for _, spec := range c.Tools {
		tool, err := buildHTTPTool(c.Name, u, headers, timeout, spec, client)
		if err != nil {
			return nil, err
		}
		if _, dup := r.Get(tool.Spec.Name); dup {
			return nil, fmt.Errorf("工具名 %s 已被其他连接器使用", tool.Spec.Name)
		}
		built = append(built, tool)
	}
	names := make([]string, 0, len(built))
	for _, t := range built {
		if err := r.Register(t); err != nil {
			return nil, err
		}
		names = append(names, t.Spec.Name)
	}
	return names, nil
}

// LoadConnectors 读取 connectors.yaml 并注册为工具。vars 提供 SELF_URL 等内置变量。
func LoadConnectors(r *Registry, path string, vars map[string]string, client *http.Client) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	conns, err := ParseConnectors(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	lookup := func(name string) (string, bool) {
		if v, ok := vars[name]; ok {
			return v, true
		}
		return os.LookupEnv(name)
	}
	var loaded []string
	for _, c := range conns {
		if !c.IsEnabled(lookup) {
			continue
		}
		if _, err := c.Register(r, lookup, client); err != nil {
			return nil, err
		}
		loaded = append(loaded, c.Name)
	}
	return loaded, nil
}

var rePathParam = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

func buildHTTPTool(connector string, base *url.URL, headers map[string]string, timeout time.Duration, spec HTTPToolSpec, client *http.Client) (*Tool, error) {
	if spec.Name == "" || spec.Path == "" {
		return nil, fmt.Errorf("连接器 %s 有接口缺少 name 或 path", connector)
	}
	method := strings.ToUpper(spec.Method)
	if method == "" {
		method = http.MethodGet
	}
	risk := spec.Risk
	if risk == "" {
		// 默认按 HTTP 方法推断：除 GET 外都视为写操作，需要确认。
		risk = RiskRead
		if method != http.MethodGet {
			risk = RiskWrite
		}
	}
	props := map[string]map[string]any{}
	var required []string
	for name, p := range spec.Params {
		t := p.Type
		if t == "" {
			t = "string"
		}
		prop := map[string]any{"type": t, "description": p.Description}
		if len(p.Enum) > 0 {
			enum := make([]any, len(p.Enum))
			for i, e := range p.Enum {
				enum[i] = e
			}
			prop["enum"] = enum
		}
		props[name] = prop
		if p.Required {
			required = append(required, name)
		}
	}
	queryParams := map[string]bool{}
	for _, q := range spec.Query {
		queryParams[q] = true
	}
	desc := spec.Description
	if risk.NeedsConfirm() {
		desc += "（写操作：执行前会请用户确认）"
	}
	return &Tool{
		Spec:      llm.ToolSpec{Name: spec.Name, Description: desc, Parameters: Schema(required, props)},
		Risk:      risk,
		Connector: connector,
		Dedupe:    spec.Dedupe,
		Run: func(ctx context.Context, args map[string]any) (any, error) {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			used := map[string]bool{}
			var pathErr error
			var plainPath, rawPath strings.Builder
			last := 0
			for _, loc := range rePathParam.FindAllStringSubmatchIndex(spec.Path, -1) {
				seg := spec.Path[last:loc[0]]
				plainPath.WriteString(seg)
				rawPath.WriteString(seg)
				name := spec.Path[loc[2]:loc[3]]
				used[name] = true
				v := fmt.Sprint(args[name])
				if args[name] == nil || v == "" {
					pathErr = fmt.Errorf("缺少路径参数 %s", name)
					break
				}
				if v == "." || v == ".." {
					pathErr = fmt.Errorf("路径参数 %s 不合法", name)
					break
				}
				plainPath.WriteString(v)
				// PathEscape 防止 ../ 或 / 之类的路径穿越，同时配合 RawPath 避免二次转义
				rawPath.WriteString(url.PathEscape(v))
				last = loc[1]
			}
			plainPath.WriteString(spec.Path[last:])
			rawPath.WriteString(spec.Path[last:])
			if pathErr != nil {
				return nil, pathErr
			}
			target := *base
			target.Path = strings.TrimRight(base.Path, "/") + plainPath.String()
			target.RawPath = strings.TrimRight(base.EscapedPath(), "/") + rawPath.String()
			q := target.Query()
			body := map[string]any{}
			for k, v := range args {
				if used[k] {
					continue
				}
				if _, declared := spec.Params[k]; !declared {
					continue // 只发送声明过的参数
				}
				if queryParams[k] || method == http.MethodGet || method == http.MethodDelete {
					q.Set(k, fmt.Sprint(v))
				} else {
					body[k] = v
				}
			}
			target.RawQuery = q.Encode()
			var reader io.Reader
			if method != http.MethodGet && method != http.MethodDelete {
				b, _ := json.Marshal(body)
				reader = bytes.NewReader(b)
			}
			req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Accept", "application/json")
			if reader != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if a, ok := ActorFrom(ctx); ok {
				req.Header.Set("X-Dapeng-User", a.Email)
				req.Header.Set("X-Dapeng-User-Name", url.QueryEscape(a.Name))
				req.Header.Set("X-Dapeng-Workspace", a.Workspace)
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, fmt.Errorf("请求 %s 失败: %w", connector, err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return nil, err
			}
			var out any
			if json.Unmarshal(raw, &out) != nil {
				out = string(raw)
			}
			if resp.StatusCode >= 400 {
				return nil, fmt.Errorf("%s 返回 %d: %s", connector, resp.StatusCode, truncateText(string(raw), 300))
			}
			return pick(out, spec.Pick), nil
		},
	}, nil
}

func pick(v any, fields []string) any {
	if len(fields) == 0 {
		return v
	}
	filter := func(obj map[string]any) map[string]any {
		out := map[string]any{}
		for _, f := range fields {
			if x, ok := obj[f]; ok {
				out[f] = x
			}
		}
		return out
	}
	switch x := v.(type) {
	case map[string]any:
		return filter(x)
	case []any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			if obj, ok := item.(map[string]any); ok {
				out = append(out, filter(obj))
			} else {
				out = append(out, item)
			}
		}
		return out
	}
	return v
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ErrToolRejected 表示用户拒绝了写操作。
var ErrToolRejected = errors.New("用户拒绝执行")
