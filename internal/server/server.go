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
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// Server 是 HTTP 服务。
type Server struct {
	App    *app.App
	Static fs.FS // 前端构建产物，可为 nil
	evalMu sync.Mutex
}

// Handler 返回路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }

	api("GET /api/info", s.info)
	api("GET /api/agents", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Agent.ListProfiles()) })
	api("GET /api/tools", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Tools.List()) })
	api("POST /api/chat", s.chat)
	api("POST /api/runs/{id}/confirm", s.confirm)
	api("POST /api/runs/{id}/feedback", s.feedback)

	api("GET /api/kb/docs", s.kbDocs)
	api("POST /api/kb/docs", s.kbAdd)
	api("POST /api/kb/upload", s.kbUpload)
	api("DELETE /api/kb/docs/{id}", s.kbDelete)
	api("POST /api/kb/search", s.kbSearch)

	api("GET /api/prompts", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Prompts.List()) })
	api("POST /api/prompts/{id}/versions", s.promptAdd)
	api("POST /api/prompts/{id}/active", s.promptActive)

	api("GET /api/workflows", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Workflows.List()) })
	api("POST /api/workflows/{id}/run", s.workflowRun)
	api("GET /api/workflow-runs", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Workflows.Runs(50)) })
	api("GET /api/workflow-runs/{id}", s.workflowGet)
	api("POST /api/workflow-runs/{id}/approve", s.workflowApprove)
	api("GET /api/automation/jobs", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Scheduler.Jobs()) })
	mux.HandleFunc("POST /api/hooks/{id}", s.hook) // Webhook 用独立的 HOOK_TOKEN

	api("GET /api/eval/cases", s.evalCases)
	api("POST /api/eval/run", s.evalRun)
	api("POST /api/eval/retrieval", s.evalRetrieval)

	api("GET /api/traces", s.traces)
	api("GET /api/traces/{id}", s.traceGet)
	api("GET /api/metrics", s.metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })

	if s.App.Biz != nil {
		mux.Handle("/mock/", s.App.Biz.Handler())
	}
	mux.Handle("/", s.static())
	return logRequests(mux)
}

func (s *Server) auth(next http.HandlerFunc) http.Handler {
	token := s.App.Cfg.AuthToken
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				writeErr(w, http.StatusUnauthorized, errors.New("需要登录令牌"))
				return
			}
		}
		next(w, r)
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
			io.WriteString(w, `<p>前端未构建：在 web/ 目录执行 npm ci && npm run build 后重新编译。API 已可用，见 /api/info。</p>`)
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

// ---- handlers ----

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	a := s.App
	writeJSON(w, 200, map[string]any{
		"mock":       a.Cfg.UseMock(),
		"model":      a.Model.Name(),
		"kb":         a.KB.Info(),
		"connectors": a.Connectors,
		"tools":      len(a.Tools.List()),
		"agents":     len(a.Agent.ListProfiles()),
		"workflows":  len(a.Workflows.List()),
		"timezone":   a.Loc.String(),
	})
}

type chatReq struct {
	Agent         string        `json:"agent"`
	Question      string        `json:"question"`
	History       []llm.Message `json:"history"`
	PromptVersion string        `json:"promptVersion"`
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	var req chatReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	stream, ok := newSSE(w)
	if !ok {
		writeErr(w, 500, errors.New("不支持流式输出"))
		return
	}
	_, err := s.App.Agent.Chat(r.Context(), agent.Input{Agent: req.Agent, Question: req.Question, History: req.History, PromptVersion: req.PromptVersion}, stream.send)
	if err != nil && !errors.Is(err, context.Canceled) {
		// 启动前的错误（参数不合法等）也通过 SSE 告诉前端
		stream.send(agent.Event{Type: "error", Data: err.Error()})
	}
}

func (s *Server) confirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Approve bool `json:"approve"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if _, ok := s.App.Agent.Waiting(r.PathValue("id")); !ok {
		writeErr(w, 404, errors.New("没有等待确认的操作（可能已处理）"))
		return
	}
	stream, ok := newSSE(w)
	if !ok {
		writeErr(w, 500, errors.New("不支持流式输出"))
		return
	}
	if _, err := s.App.Agent.Confirm(r.Context(), r.PathValue("id"), req.Approve, stream.send); err != nil && !errors.Is(err, context.Canceled) {
		stream.send(agent.Event{Type: "error", RunID: r.PathValue("id"), Data: err.Error()})
	}
}

func (s *Server) feedback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Score int    `json:"score"`
		Note  string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.App.Traces.Feedback(r.PathValue("id"), req.Score, req.Note); err != nil {
		writeErr(w, 404, errors.New("运行记录不存在"))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) kbDocs(w http.ResponseWriter, r *http.Request) {
	docs, err := s.App.KB.Documents(r.Context())
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"documents": docs, "info": s.App.KB.Info()})
}

func (s *Server) kbAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title  string   `json:"title"`
		Source string   `json:"source"`
		Text   string   `json:"text"`
		Tags   []string `json:"tags"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	doc, err := s.App.KB.Ingest(r.Context(), req.Title, req.Source, req.Text, req.Tags)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

func (s *Server) kbUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, errors.New("请上传 .md 或 .txt 文件（不超过 5MB）"))
		return
	}
	defer file.Close()
	name := path.Base(header.Filename)
	ext := strings.ToLower(path.Ext(name))
	if ext != ".md" && ext != ".txt" && ext != ".markdown" {
		writeErr(w, 400, errors.New("目前支持 .md / .txt 文件"))
		return
	}
	data, err := io.ReadAll(file)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	doc, err := s.App.KB.Ingest(r.Context(), r.FormValue("title"), "upload/"+name, string(data), nil)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

func (s *Server) kbDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.App.KB.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
		TopK  int    `json:"topK"`
		Mode  string `json:"mode"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	start := time.Now()
	hits, err := s.App.KB.Search(r.Context(), req.Query, rag.SearchOptions{TopK: req.TopK, Mode: req.Mode})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "durationMs": time.Since(start).Milliseconds()})
}

func (s *Server) promptAdd(w http.ResponseWriter, r *http.Request) {
	var v prompt.Version
	if err := decode(r, &v); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.App.Prompts.AddVersion(r.PathValue("id"), v); err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) promptActive(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.App.Prompts.SetActive(r.PathValue("id"), req.Version); err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) workflowRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := s.App.Workflows.Start(r.Context(), r.PathValue("id"), req.Inputs, "manual")
	if err != nil {
		code := 400
		if errors.Is(err, workflow.ErrNotFound) {
			code = 404
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) workflowGet(w http.ResponseWriter, r *http.Request) {
	run, ok := s.App.Workflows.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, workflow.ErrNotFound)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) workflowApprove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := s.App.Workflows.Approve(r.Context(), r.PathValue("id"), req.Approve, req.Note)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, run)
}

// hook 让业务系统用事件触发工作流（例如工单系统新建工单时回调）。必须配置 HOOK_TOKEN 才启用。
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	token := s.App.Cfg.HookToken
	if token == "" {
		writeErr(w, 404, errors.New("Webhook 未启用（设置 HOOK_TOKEN 后启用）"))
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Hook-Token")), []byte(token)) != 1 {
		writeErr(w, 401, errors.New("Webhook 令牌不正确"))
		return
	}
	var inputs map[string]string
	if err := decode(r, &inputs); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := s.App.Workflows.Start(r.Context(), r.PathValue("id"), inputs, "webhook")
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 202, map[string]string{"runId": run.ID, "status": run.Status})
}

func (s *Server) loadCases(name string) ([]eval.Case, error) {
	if name == "" {
		name = "default"
	}
	if strings.ContainsAny(name, `/\.`) {
		return nil, errors.New("评测集名称不合法")
	}
	return eval.LoadCases(s.App.Path("evals", name+".yaml"))
}

func (s *Server) evalCases(w http.ResponseWriter, r *http.Request) {
	cases, err := s.loadCases(r.URL.Query().Get("set"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, cases)
}

func (s *Server) evalRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Set      string   `json:"set"`
		Versions []string `json:"versions"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	cases, err := s.loadCases(req.Set)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if len(req.Versions) == 0 {
		req.Versions = []string{""}
	}
	if len(req.Versions) > 4 {
		writeErr(w, 400, errors.New("一次最多对比 4 个版本"))
		return
	}
	if !s.evalMu.TryLock() {
		writeErr(w, 409, errors.New("已有评测在运行，请稍后"))
		return
	}
	defer s.evalMu.Unlock()
	var sums []eval.Summary
	for _, v := range req.Versions {
		sums = append(sums, eval.Run(r.Context(), s.App.Agent, cases, v))
	}
	writeJSON(w, 200, map[string]any{"summaries": sums, "markdown": eval.Compare(sums)})
}

func (s *Server) evalRetrieval(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Set string `json:"set"`
		K   int    `json:"k"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	cases, err := s.loadCases(req.Set)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.K <= 0 {
		req.K = 3
	}
	res, err := eval.Retrieval(r.Context(), s.App.KB, cases, req.K)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) traces(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	writeJSON(w, 200, s.App.Traces.Recent(limit, r.URL.Query().Get("kind")))
}

func (s *Server) traceGet(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.App.Traces.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, errors.New("运行记录不存在"))
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 {
		hours = 24 * 7
	}
	writeJSON(w, 200, s.App.Traces.Summary(time.Now().Add(-time.Duration(hours)*time.Hour)))
}
