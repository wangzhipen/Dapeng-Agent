// Package server 提供 HTTP API（对话用 SSE 流式输出）和前端页面。
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

// SessionCookie 是浏览器登录用的 Cookie 名。
const SessionCookie = "dapeng_session"

// ClientHeader 是前端每个请求都带的头。用 Cookie 登录时，修改类请求必须带它，防止跨站请求伪造。
const ClientHeader = "X-Dapeng-Client"

// Server 是 HTTP 服务。
type Server struct {
	App    *app.App
	Static fs.FS // 前端构建产物，可为 nil
	evalMu sync.Mutex
	mx     *metrics
	lim    *limiter
	oidc   *oidcProvider // 企业单点登录，未配置时为 nil
	py     pyProbe       // agent-py 是否在线，缓存一分钟
}

// call 是一次已通过认证的请求的上下文。
type call struct {
	P    auth.Principal
	WS   string       // 工作空间，只有空间级接口才有
	Role auth.Role    // 调用者在该空间的角色
	RT   *app.Runtime // 该空间的运行环境
	IP   string
}

type handler func(w http.ResponseWriter, r *http.Request, c *call)

// audit 记一条审计日志，调用者和空间从请求里取。
func (c *call) audit(s *Server, r *http.Request, action, target, detail string, err error) {
	e := audit.Entry{Workspace: c.WS, ActorID: c.P.User.ID, Actor: actorName(c.P.User), Action: action, Target: target, Detail: detail, IP: c.IP}
	if err != nil {
		e.Result = "failed"
		if errors.Is(err, auth.ErrForbidden) {
			e.Result = "denied"
		}
		// 失败时总是记下原因，排查时不用再翻服务端日志
		if e.Detail == "" {
			e.Detail = err.Error()
		} else {
			e.Detail += "；失败原因：" + err.Error()
		}
	}
	s.App.Audit.Write(r.Context(), e)
}

// toolCtx 在请求的 ctx 里带上调用者，连接器调用业务系统时通过请求头告诉对方是谁在操作。
func (c *call) toolCtx(r *http.Request) context.Context {
	return tools.WithActor(r.Context(), tools.Actor{Email: c.P.User.Email, Name: c.P.User.Name, Workspace: c.WS})
}

func actorName(u auth.User) string {
	if u.Email != "" {
		return u.Email
	}
	return u.Name
}

// Handler 返回路由。
func (s *Server) Handler() http.Handler {
	s.mx, s.lim = newMetrics(), newLimiter()
	if c := oidcFromEnv(); c != nil {
		s.oidc = &oidcProvider{cfg: c, client: &http.Client{Timeout: 20 * time.Second}}
	}
	trustProxy.Store(s.App.Cfg.TrustProxy)
	mux := http.NewServeMux()
	// ws 注册空间级接口：需要登录，并且在当前空间里至少有 min 角色
	ws := func(pattern string, min auth.Role, h handler) { mux.Handle(pattern, s.authed(h, scopeWorkspace, min)) }
	// user 注册账号级接口：只需要登录
	user := func(pattern string, h handler) { mux.Handle(pattern, s.authed(h, scopeUser, "")) }
	// super 注册平台管理接口：需要平台管理员
	super := func(pattern string, h handler) { mux.Handle(pattern, s.authed(h, scopeSuper, "")) }
	v, m, a := auth.RoleViewer, auth.RoleMember, auth.RoleAdmin

	// 登录和账号
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.HandleFunc("GET /api/auth/options", s.authOptions)
	mux.HandleFunc("GET /api/auth/oidc/start", s.oidcStart)
	mux.HandleFunc("GET /api/auth/oidc/callback", s.oidcCallback)
	user("GET /api/me", s.me)
	user("POST /api/me/password", s.changePassword)
	user("GET /api/me/keys", s.listKeys)
	user("POST /api/me/keys", s.createKey)
	user("DELETE /api/me/keys/{id}", s.deleteKey)

	// 平台管理
	super("GET /api/admin/users", s.adminUsers)
	super("POST /api/admin/users", s.adminCreateUser)
	super("PATCH /api/admin/users/{id}", s.adminUpdateUser)
	super("DELETE /api/admin/users/{id}", s.adminDeleteUser)
	super("GET /api/admin/workspaces", s.adminWorkspaces)
	super("POST /api/admin/workspaces", s.adminCreateWorkspace)
	super("PATCH /api/admin/workspaces/{id}", s.adminUpdateWorkspace)
	super("DELETE /api/admin/workspaces/{id}", s.adminDeleteWorkspace)
	super("GET /api/admin/audit", s.adminAudit)
	super("GET /api/admin/settings/model", s.getModel)
	super("PUT /api/admin/settings/model", s.saveModel)
	super("DELETE /api/admin/settings/model", s.resetModel)
	super("POST /api/admin/settings/model/test", s.testModel)
	super("POST /api/admin/settings/model/embedder/retry", s.retryEmbedder)
	super("GET /api/admin/connectors", s.listConnectors)
	super("POST /api/admin/connectors", s.saveConnector)
	super("POST /api/admin/connectors/reload", s.reloadConnectors)
	super("PUT /api/admin/connectors/{name}", s.saveConnector)
	super("DELETE /api/admin/connectors/{name}", s.deleteConnector)
	super("POST /api/admin/connectors/{name}/enable", s.enableConnector)
	super("POST /api/admin/connectors/{name}/test", s.testConnector)
	super("PUT /api/admin/vars/{name}", s.setVar)
	super("DELETE /api/admin/vars/{name}", s.deleteVar)

	// 空间成员和审计
	ws("GET /api/workspace/model", a, s.getWSModel)
	ws("PUT /api/workspace/model", a, s.saveWSModel)
	ws("DELETE /api/workspace/model", a, s.resetWSModel)
	ws("GET /api/members", v, s.members)
	ws("POST /api/members", a, s.addMember)
	ws("PATCH /api/members/{id}", a, s.updateMember)
	ws("DELETE /api/members/{id}", a, s.removeMember)
	ws("GET /api/audit", a, s.workspaceAudit)

	// 智能体
	ws("GET /api/info", v, s.info)
	ws("GET /api/agents", v, func(w http.ResponseWriter, r *http.Request, c *call) { writeJSON(w, 200, c.RT.Agent.ListProfiles()) })
	ws("GET /api/tools", v, func(w http.ResponseWriter, r *http.Request, c *call) { writeJSON(w, 200, c.RT.Tools.List()) })
	ws("POST /api/tools/{name}/call", v, s.callTool)
	ws("POST /api/tools/{name}/dedupe", v, s.dedupeTool)
	ws("POST /api/tools/{name}/confirm-execute", m, s.confirmExecuteTool)
	ws("POST /api/chat", v, s.chat)
	ws("GET /api/conversations", v, s.listConversations)
	ws("POST /api/conversations", v, s.createConversation)
	ws("GET /api/conversations/{id}", v, s.getConversation)
	ws("PUT /api/conversations/{id}", v, s.updateConversation)
	ws("DELETE /api/conversations/{id}", v, s.deleteConversation)
	ws("GET /api/conversations/{id}/export", v, s.exportConversation)
	ws("POST /api/runs/{id}/confirm", m, s.confirm)
	ws("POST /api/runs/{id}/feedback", v, s.feedback)

	// 知识库
	ws("GET /api/kb/docs", v, s.kbDocs)
	ws("POST /api/kb/docs", m, s.kbAdd)
	ws("POST /api/kb/upload", m, s.kbUpload)
	ws("DELETE /api/kb/docs/{id}", m, s.kbDelete)
	ws("PUT /api/kb/docs/{id}/access", a, s.kbSetAccess)
	ws("PUT /api/kb/docs/{id}/topics", a, s.kbSetTopics)
	ws("GET /api/notify/channels", m, s.notifyList)
	ws("POST /api/notify/channels", a, s.notifySave)
	ws("PUT /api/notify/channels/{id}", a, s.notifySave)
	ws("DELETE /api/notify/channels/{id}", a, s.notifyDelete)
	ws("POST /api/notify/channels/{id}/test", a, s.notifyTest)
	ws("POST /api/kb/search", v, s.kbSearch)
	ws("POST /api/kb/debug", v, s.kbDebug)
	ws("POST /api/kb/chunk-preview", v, s.kbChunkPreview)
	ws("GET /api/kb/docs/{id}/chunks", v, s.kbDocChunks)
	ws("GET /api/kb/config", v, s.kbConfig)
	ws("PUT /api/kb/config", a, s.kbSetConfig)
	ws("POST /api/kb/reindex", a, s.kbReindex)

	// 提示词
	ws("GET /api/prompts", v, func(w http.ResponseWriter, r *http.Request, c *call) { writeJSON(w, 200, c.RT.Prompts.List()) })
	ws("POST /api/prompts/{id}/versions", a, s.promptAdd)
	ws("POST /api/prompts/{id}/active", a, s.promptActive)
	ws("GET /api/prompts/{id}/diff", v, s.promptDiff)

	// 工作流和自动化
	ws("GET /api/workflows", v, func(w http.ResponseWriter, r *http.Request, c *call) { writeJSON(w, 200, c.RT.Workflows.List()) })
	ws("GET /api/workflow-templates", v, func(w http.ResponseWriter, r *http.Request, c *call) { writeJSON(w, 200, c.RT.Workflows.Templates()) })
	ws("POST /api/workflows", m, s.workflowCreate)
	ws("POST /api/workflows/validate", v, s.workflowValidate)
	ws("POST /api/workflows/test-run", m, s.workflowTestRun)
	ws("POST /api/workflows/debug-step", m, s.workflowDebugStep)
	ws("POST /api/workflows/parse-yaml", v, s.workflowParseYAML)
	ws("GET /api/workflows/{id}", v, s.workflowDef)
	ws("PUT /api/workflows/{id}", m, s.workflowUpdate)
	ws("DELETE /api/workflows/{id}", a, s.workflowDelete)
	ws("GET /api/workflows/{id}/yaml", v, s.workflowExportYAML)
	ws("GET /api/workflows/{id}/versions", v, s.workflowVersions)
	ws("GET /api/workflows/{id}/versions/{v}", v, s.workflowVersion)
	ws("POST /api/workflows/{id}/versions/{v}/restore", m, s.workflowRestore)
	ws("POST /api/workflows/{id}/webhook", a, s.workflowWebhookOn)
	ws("DELETE /api/workflows/{id}/webhook", a, s.workflowWebhookOff)
	ws("POST /api/workflows/{id}/run", m, s.workflowRun)
	ws("GET /api/workflow-runs", v, func(w http.ResponseWriter, r *http.Request, c *call) {
		limit := 50
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 300 {
			limit = n
		}
		writeJSON(w, 200, c.RT.Workflows.RunsOf(r.URL.Query().Get("workflow"), limit))
	})
	ws("GET /api/workflow-runs/{id}", v, s.workflowGet)
	ws("POST /api/workflow-runs/{id}/approve", m, s.workflowApprove)
	ws("GET /api/automation/jobs", v, s.jobs)
	mux.HandleFunc("POST /api/hooks/{id}", s.hook) // Webhook 用独立的 HOOK_TOKEN

	// LangChain / LlamaIndex 服务（agent-py）
	ws("GET /api/frameworks/status", v, s.frameworksStatus)
	ws("POST /api/frameworks/{op}", v, s.frameworksProxy)
	ws("GET /api/frameworks/{op}", v, s.frameworksProxy)
	mux.HandleFunc("GET /api/internal/llm-config", s.internalLLMConfig)

	// 评测和观测
	ws("GET /api/eval/cases", v, s.evalCases)
	ws("GET /api/eval/sets", v, s.evalSets)
	ws("POST /api/eval/run", m, s.evalRun)
	ws("POST /api/eval/retrieval", m, s.evalRetrieval)
	ws("POST /api/eval/chunking", m, s.evalChunking)
	ws("GET /api/eval/feedback", v, s.evalFeedbackList)
	ws("POST /api/eval/feedback", m, s.evalFeedbackAdd)
	ws("PUT /api/eval/feedback/{id}", m, s.evalFeedbackSave)
	ws("DELETE /api/eval/feedback/{id}", m, s.evalFeedbackDelete)
	ws("GET /api/eval/experiments", v, s.experiments)
	ws("GET /api/eval/experiments/{id}", v, s.experimentGet)
	ws("DELETE /api/eval/experiments/{id}", a, s.experimentDelete)
	ws("GET /api/traces", v, s.traces)
	ws("GET /api/traces/{id}", v, s.traceGet)
	ws("GET /api/metrics", v, s.metrics)

	// 运维
	super("GET /api/admin/ops", s.opsStatus)
	super("POST /api/admin/ops/backup", s.opsBackup)
	super("POST /api/admin/ops/prune", s.opsPrune)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, 404, errors.New("接口不存在")) })

	if s.App.Biz != nil {
		mux.Handle("/mock/", s.App.Biz.Handler())
	}
	mux.Handle("/", s.static())
	return s.mx.middleware(logRequests(securityHeaders(mux)))
}

type scope int

const (
	scopeUser scope = iota
	scopeWorkspace
	scopeSuper
)

// passwordPaths 是必须修改初始密码时仍然允许访问的接口。
var passwordPaths = map[string]bool{"/api/me": true, "/api/me/password": true}

// authed 做认证、防跨站伪造、改密拦截、空间解析和角色检查。
func (s *Server) authed(h handler, sc scope, min auth.Role) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &call{IP: clientIP(r)}
		p, viaCookie, err := s.principal(r)
		if err != nil {
			code := http.StatusUnauthorized
			if errors.Is(err, auth.ErrDisabled) {
				code = http.StatusForbidden
			} else if !errors.Is(err, auth.ErrUnauthorized) {
				authErr(w, err)
				return
			}
			writeErr(w, code, err)
			return
		}
		c.P = p
		if viaCookie && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(ClientHeader) == "" {
			writeErr(w, http.StatusForbidden, errors.New("请求缺少 "+ClientHeader+" 头"))
			return
		}
		if p.User.MustChangePassword && p.Via == "session" && !passwordPaths[r.URL.Path] {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "请先修改初始密码", "code": "must_change_password"})
			return
		}
		if !s.allow(w, r, p) {
			return
		}
		switch sc {
		case scopeSuper:
			if !p.User.SuperAdmin {
				writeErr(w, http.StatusForbidden, errors.New("需要平台管理员权限"))
				return
			}
		case scopeWorkspace:
			id := r.Header.Get("X-Workspace")
			if id == "" {
				id = r.URL.Query().Get("workspace")
			}
			if id == "" {
				id = s.defaultWorkspace(p.User)
			}
			role, ok := s.App.Auth.RoleIn(p.User, id)
			if !ok {
				writeErr(w, http.StatusForbidden, errors.New("你不是这个工作空间的成员，或空间不存在"))
				return
			}
			if role.Rank() < min.Rank() {
				writeErr(w, http.StatusForbidden, errors.New(roleHint(min)))
				return
			}
			rt, err := s.App.Runtime(r.Context(), id)
			if err != nil {
				authErr(w, err)
				return
			}
			c.WS, c.Role, c.RT = id, role, rt
			// 知识库按文档的可见范围过滤：对话、工作流、检索都从 ctx 里取检索人
			r = r.WithContext(rag.WithViewer(r.Context(), rag.Viewer{Email: p.User.Email, Role: string(role), Admin: role == auth.RoleAdmin || p.User.SuperAdmin}))
		}
		h(w, r, c)
	})
}

func roleHint(min auth.Role) string {
	switch min {
	case auth.RoleAdmin:
		return "需要空间管理员权限"
	case auth.RoleMember:
		return "只读成员不能执行这个操作，请联系空间管理员"
	}
	return "没有权限"
}

// principal 从 Bearer 令牌或 Cookie 识别调用者。
func (s *Server) principal(r *http.Request) (auth.Principal, bool, error) {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		if sys := s.App.Cfg.AuthToken; sys != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(sys)) == 1 {
			return auth.SystemPrincipal(), false, nil
		}
		p, err := s.App.Auth.Authenticate(r.Context(), tok)
		return p, false, err
	}
	if ck, err := r.Cookie(SessionCookie); err == nil && ck.Value != "" {
		p, err := s.App.Auth.Authenticate(r.Context(), ck.Value)
		return p, true, err
	}
	return auth.Principal{}, false, auth.ErrUnauthorized
}

// defaultWorkspace 在请求没指定空间时选一个：优先默认空间，否则第一个能访问的。
func (s *Server) defaultWorkspace(u auth.User) string {
	if _, ok := s.App.Auth.RoleIn(u, auth.DefaultWorkspace); ok {
		return auth.DefaultWorkspace
	}
	if ws := s.App.Auth.WorkspacesFor(u); len(ws) > 0 {
		return ws[0].ID
	}
	return auth.DefaultWorkspace
}

// clientIP 取调用方 IP。设置 TRUST_PROXY=true 时（服务放在自己的反向代理后面）使用 X-Forwarded-For 的第一个地址或 X-Real-IP。
func clientIP(r *http.Request) string {
	if trustProxy.Load() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			if ip := net.ParseIP(strings.TrimSpace(first)); ip != nil {
				return ip.String()
			}
		}
		if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			slog.Debug("request", "method", r.Method, "path", r.URL.Path, "ms", time.Since(start).Milliseconds())
		}
	})
}

func (s *Server) static() http.Handler {
	if s.Static == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<p>前端未构建：在 web/ 目录执行 npm ci && npm run build 后重新编译。API 已可用，见 /healthz。</p>`)
		})
	}
	files := http.FileServer(http.FS(s.Static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.Static, p); err != nil {
			// 单页应用：未知路径返回 index.html
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// authErr 把账号服务的错误映射成 HTTP 状态码；未知错误只记日志，不把内部细节返回给调用方。
func authErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, auth.ErrInvalid):
		code = 400
	case errors.Is(err, auth.ErrUnauthorized), errors.Is(err, auth.ErrBadCredentials):
		code = 401
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, auth.ErrDisabled):
		code = 403
	case errors.Is(err, auth.ErrNotFound):
		code = 404
	case errors.Is(err, auth.ErrConflict):
		code = 409
	case errors.Is(err, auth.ErrLocked):
		code = 429
	}
	if code == 500 {
		slog.Error("内部错误", "err", err)
		err = errors.New("服务器内部错误，请查看服务日志")
	}
	writeErr(w, code, err)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(v); err != nil {
		return errors.New("请求体不是合法 JSON")
	}
	return nil
}

// sse 把智能体事件写成 Server-Sent Events。
type sse struct {
	w  http.ResponseWriter
	f  http.Flusher
	mu sync.Mutex
}

func newSSE(w http.ResponseWriter) (*sse, bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	f.Flush()
	return &sse{w: w, f: f}, true
}

func (s *sse) send(ev agent.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(ev)
	io.WriteString(s.w, "data: ")
	s.w.Write(b)
	io.WriteString(s.w, "\n\n")
	s.f.Flush()
}
