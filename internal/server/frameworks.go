package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
)

// callTool 让外部框架（agent-py 里的 LangChain 智能体）调用本空间的只读工具。
// 写操作和高危操作必须走对话里的人工确认，这里一律拒绝。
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
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	out, err := tool.Run(ctx, req.Args)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"tool": name, "result": out, "durationMs": time.Since(start).Milliseconds()})
}

// pyOps 是控制台可以转发给 agent-py 的接口，键是控制台路径，值是 agent-py 路径。
var pyOps = map[string]string{
	"agent":     "/v1/agent/chat",
	"query":     "/v1/rag/query",
	"eval":      "/v1/rag/eval",
	"retrieve":  "/v1/rag/retrieve",
	"reindex":   "/v1/rag/local/reindex",
	"documents": "/v1/rag/local/documents",
}

var pyClient = &http.Client{Timeout: 5 * time.Minute}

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
// agent-py 回调本服务时用的就是调用者的身份和权限。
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
	resp, err := pyClient.Do(req)
	if err != nil {
		writeErr(w, 502, errors.New("连接不上 agent-py："+err.Error()))
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 16<<20))
}
