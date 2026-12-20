package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

// callTool 让外部框架（agent-py 里的 LangChain 智能体）调用本空间的只读工具。
// 写操作和高危操作必须经人工确认，这里一律拒绝。
func (s *Server) callTool(w http.ResponseWriter, r *http.Request, c *call) {
	name := r.PathValue("name")
	tool, ok := c.RT.Tools.Get(name)
	if !ok {
		writeErr(w, 404, fmt.Errorf("工具 %s 不存在", name))
		return
	}
	if tool.Risk.NeedsConfirm() {
		err := fmt.Errorf("工具 %s 会修改数据（%s），只能在控制台对话里经人工确认后执行", name, tool.Risk)
		c.audit(s, r, "tool.call", name, "", err)
		writeErr(w, 403, err)
		return
	}
	var req struct {
		Args map[string]any `json:"args"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	ctx, cancel := context.WithTimeout(c.toolCtx(r), 30*time.Second)
	defer cancel()
	start := time.Now()
	out, err := tool.Run(ctx, req.Args)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"tool": name, "result": out, "durationMs": time.Since(start).Milliseconds()})
}

// dedupeTool 在写操作请用户确认前查重（只调用只读查重接口，不产生副作用），供 LangGraph HITL 确认卡片展示相似记录。
func (s *Server) dedupeTool(w http.ResponseWriter, r *http.Request, c *call) {
	name := r.PathValue("name")
	tool, ok := c.RT.Tools.Get(name)
	if !ok {
		writeErr(w, 404, fmt.Errorf("工具 %s 不存在", name))
		return
	}
	var req struct {
		Args map[string]any `json:"args"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	ctx, cancel := context.WithTimeout(c.toolCtx(r), 8*time.Second)
	defer cancel()
	sim, err := tools.FindSimilar(ctx, c.RT.Tools, tool, req.Args)
	if err != nil {
		writeJSON(w, 200, map[string]any{"similar": []tools.Similar{}, "warning": err.Error()})
		return
	}
	if sim == nil {
		sim = []tools.Similar{}
	}
	writeJSON(w, 200, map[string]any{"similar": sim})
}

// confirmExecuteTool 在外部框架（LangGraph HITL）经有权限成员明确人工确认后执行写操作，
// 强制校验 member 角色、确认头与参数 Schema，并写入审计日志。
func (s *Server) confirmExecuteTool(w http.ResponseWriter, r *http.Request, c *call) {
	if r.Header.Get("X-Dapeng-Confirm") != "approved" {
		writeErr(w, 403, errors.New("缺少人工确认标记（X-Dapeng-Confirm: approved）"))
		return
	}
	name := r.PathValue("name")
	tool, ok := c.RT.Tools.Get(name)
	if !ok {
		writeErr(w, 404, fmt.Errorf("工具 %s 不存在", name))
		return
	}
	var req struct {
		Args map[string]any `json:"args"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	rawArgs, _ := json.Marshal(req.Args)
	args, err := tools.ParseArgs(tool, string(rawArgs))
	if err != nil {
		c.audit(s, r, "tool.approve", name, "LangChain 确认执行参数校验失败", err)
		writeErr(w, 400, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.toolCtx(r), 30*time.Second)
	defer cancel()
	start := time.Now()
	out, err := tool.Run(ctx, args)
	c.audit(s, r, "tool.approve", name, "LangChain 人工确认执行", err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	resp := map[string]any{"tool": name, "result": out, "durationMs": time.Since(start).Milliseconds()}
	if triggered := c.RT.Workflows.TriggerByTool(c.toolCtx(r), name, args, out, "langchain"); len(triggered) > 0 {
		resp["triggeredWorkflows"] = triggered
	}
	writeJSON(w, 200, resp)
}

// internalLLMConfig 仅供配置了 PY_SERVICE_TOKEN 的内网 agent-py 同步控制台热更新的模型配置。
// 未配置 PY_SERVICE_TOKEN 时返回 404；令牌不匹配返回 401，绝不向普通用户开放。
func (s *Server) internalLLMConfig(w http.ResponseWriter, r *http.Request) {
	tok := s.App.Cfg.PyServiceToken
	if tok == "" {
		writeErr(w, 404, errors.New("接口不存在"))
		return
	}
	got := r.Header.Get("X-Service-Token")
	if subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
		writeErr(w, 401, errors.New("无效的服务令牌"))
		return
	}
	ws := r.Header.Get("X-Workspace")
	if ws == "" {
		ws = auth.DefaultWorkspace
	}
	plat := s.App.ActiveModel()
	chat := plat
	if wm, err := s.App.Settings.WorkspaceModel(r.Context(), ws); err == nil && wm != nil {
		chat.Provider = wm.Provider
		chat.BaseURL = wm.BaseURL
		chat.Model = wm.Model
		chat.APIKey = wm.APIKey
	}
	embedBase := plat.EmbedBaseURL
	if embedBase == "" {
		embedBase = plat.BaseURL
	}
	embedKey := plat.EmbedAPIKey
	if embedKey == "" {
		embedKey = plat.APIKey
	}
	writeJSON(w, 200, map[string]any{
		"provider":     chat.Provider,
		"mock":         chat.Provider == "mock",
		"baseUrl":      chat.BaseURL,
		"apiKey":       chat.APIKey,
		"model":        chat.Model,
		"embedModel":   plat.EmbedModel,
		"embedBaseUrl": embedBase,
		"embedApiKey":  embedKey,
		"embedDim":     plat.EmbedDim,
	})
}

// pyOps 是控制台可以转发给 agent-py 的接口，键是控制台路径，值是 agent-py 路径。
var pyOps = map[string]string{
	"agent":         "/v1/agent/chat",
	"agent_stream":  "/v1/agent/stream",
	"agent_confirm": "/v1/agent/confirm",
	"query":         "/v1/rag/query",
	"query_stream":  "/v1/rag/query/stream",
	"eval":          "/v1/rag/eval",
	"retrieve":      "/v1/rag/retrieve",
	"reindex":       "/v1/rag/local/reindex",
	"documents":     "/v1/rag/local/documents",
}

var pyClient = &http.Client{Timeout: 5 * time.Minute}

// pyStreamClient 用于 SSE 流式转发：不限制整条流的总时长，只设响应头超时。
var pyStreamClient = func() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &http.Client{Transport: tr}
}()

// frameworksStatus 返回 agent-py 是否配置、是否在线以及它报告的框架版本。
// pyProbe 缓存 agent-py 的在线状态，侧栏据此决定是否显示「LangChain · LlamaIndex」。
type pyProbe struct {
	mu     sync.Mutex
	at     time.Time
	online bool
}

// pyOnline 返回 agent-py 是否可用：没配置地址时为 false；否则最多一分钟探测一次 /healthz。
func (s *Server) pyOnline(ctx context.Context) bool {
	base := s.App.Cfg.PyAgentURL
	if base == "" {
		return false
	}
	s.py.mu.Lock()
	defer s.py.mu.Unlock()
	if !s.py.at.IsZero() && time.Since(s.py.at) < time.Minute {
		return s.py.online
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	resp, err := pyClient.Do(req)
	s.py.online = err == nil && resp.StatusCode == 200
	if err == nil {
		resp.Body.Close()
	}
	s.py.at = time.Now()
	return s.py.online
}

func (s *Server) frameworksStatus(w http.ResponseWriter, r *http.Request, c *call) {
	base := s.App.Cfg.PyAgentURL
	if base == "" {
		writeJSON(w, 200, map[string]any{"configured": false})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	resp, err := pyClient.Do(req)
	if err != nil {
		writeJSON(w, 200, map[string]any{"configured": true, "online": false, "error": "连接不上 agent-py：" + err.Error()})
		return
	}
	defer resp.Body.Close()
	var info map[string]any
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info) != nil {
		writeJSON(w, 200, map[string]any{"configured": true, "online": false, "error": fmt.Sprintf("agent-py 返回 %d", resp.StatusCode)})
		return
	}
	writeJSON(w, 200, map[string]any{"configured": true, "online": true, "info": info})
}

// frameworksProxy 把控制台的请求转给 agent-py，并带上调用者自己的凭据和空间，
// agent-py 回调本服务时用的就是调用者的身份和权限；支持 JSON 与 SSE 流式透明透传。
func (s *Server) frameworksProxy(w http.ResponseWriter, r *http.Request, c *call) {
	base := s.App.Cfg.PyAgentURL
	if base == "" {
		writeErr(w, 503, errors.New("没有配置 PY_AGENT_URL，LangChain / LlamaIndex 服务未启用"))
		return
	}
	op := r.PathValue("op")
	path, ok := pyOps[op]
	if !ok {
		writeErr(w, 404, errors.New("接口不存在"))
		return
	}
	// 重建本地索引会改动 agent-py 的数据，只让空间管理员做
	if op == "reindex" && c.Role.Rank() < auth.RoleAdmin.Rank() {
		writeErr(w, 403, errors.New(roleHint(auth.RoleAdmin)))
		return
	}
	// 确认写操作至少需要空间成员权限
	if op == "agent_confirm" && c.Role.Rank() < auth.RoleMember.Rank() {
		writeErr(w, 403, errors.New(roleHint(auth.RoleMember)))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	method := http.MethodPost
	if op == "documents" {
		method = http.MethodGet
	}
	target := base + path
	if method == http.MethodGet && r.URL.RawQuery != "" {
		q := r.URL.Query()
		q.Del("workspace")
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(r.Context(), method, target, strings.NewReader(string(body)))
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	for _, h := range []string{"Authorization", "Cookie", ClientHeader} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	// 让 agent-py 知道走 Cookie 登录时要带上客户端头
	if req.Header.Get(ClientHeader) == "" {
		req.Header.Set(ClientHeader, "console")
	}
	req.Header.Set("X-Workspace", c.WS)
	if t := s.App.Cfg.PyServiceToken; t != "" {
		req.Header.Set("X-Service-Token", t)
	}
	isStreamOp := op == "agent_stream" || op == "agent_confirm" || op == "query_stream"
	client := pyClient
	if isStreamOp {
		client = pyStreamClient
	}
	resp, err := client.Do(req)
	if err != nil {
		writeErr(w, 502, errors.New("连接不上 agent-py："+err.Error()))
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		flusher, canFlush := w.(http.Flusher)
		if canFlush {
			flusher.Flush()
		}
		buf := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if rerr != nil {
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 16<<20))
}
