package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// 空间级接口：都在调用者当前工作空间的运行环境里执行。

func (s *Server) info(w http.ResponseWriter, r *http.Request, c *call) {
	a := s.App
	writeJSON(w, 200, map[string]any{
		"mock":       a.Cfg.UseMock(),
		"model":      a.Model.Name(),
		"kb":         c.RT.KB.Info(),
		"connectors": a.Connectors,
		"tools":      len(c.RT.Tools.List()),
		"agents":     len(c.RT.Agent.ListProfiles()),
		"workflows":  len(c.RT.Workflows.List()),
		"timezone":   a.Loc.String(),
		"workspace":  c.WS,
		"role":       c.Role,
		"storage":    a.Store.Name(),
	})
}

type chatReq struct {
	Agent         string        `json:"agent"`
	Question      string        `json:"question"`
	History       []llm.Message `json:"history"`
	PromptVersion string        `json:"promptVersion"`
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, c *call) {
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
	_, err := c.RT.Agent.Chat(r.Context(), agent.Input{Agent: req.Agent, Question: req.Question, History: req.History, PromptVersion: req.PromptVersion}, stream.send)
	if err != nil && !errors.Is(err, context.Canceled) {
		// 启动前的错误（参数不合法等）也通过 SSE 告诉前端
		stream.send(agent.Event{Type: "error", Data: err.Error()})
	}
}

func (s *Server) confirm(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Approve bool `json:"approve"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if _, ok := c.RT.Agent.Waiting(r.PathValue("id")); !ok {
		writeErr(w, 404, errors.New("没有等待确认的操作（可能已处理）"))
		return
	}
	stream, ok := newSSE(w)
	if !ok {
		writeErr(w, 500, errors.New("不支持流式输出"))
		return
	}
	action := "tool.reject"
	if req.Approve {
		action = "tool.approve"
	}
	c.audit(s, r, action, r.PathValue("id"), "", nil)
	if _, err := c.RT.Agent.Confirm(r.Context(), r.PathValue("id"), req.Approve, stream.send); err != nil && !errors.Is(err, context.Canceled) {
		stream.send(agent.Event{Type: "error", RunID: r.PathValue("id"), Data: err.Error()})
	}
}

func (s *Server) feedback(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Score int    `json:"score"`
		Note  string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := c.RT.Traces.Feedback(r.PathValue("id"), req.Score, req.Note); err != nil {
		writeErr(w, 404, errors.New("运行记录不存在"))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) kbDocs(w http.ResponseWriter, r *http.Request, c *call) {
	docs, err := c.RT.KB.Documents(r.Context())
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"documents": docs, "info": c.RT.KB.Info()})
}

func (s *Server) kbAdd(w http.ResponseWriter, r *http.Request, c *call) {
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
	doc, err := c.RT.KB.Ingest(r.Context(), req.Title, req.Source, req.Text, req.Tags)
	c.audit(s, r, "kb.add", req.Title, req.Source, err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

func (s *Server) kbUpload(w http.ResponseWriter, r *http.Request, c *call) {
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
	doc, err := c.RT.KB.Ingest(r.Context(), r.FormValue("title"), "upload/"+name, string(data), nil)
	c.audit(s, r, "kb.upload", name, fmt.Sprintf("%d 字节", len(data)), err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

func (s *Server) kbDelete(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	title := id
	if d, ok := c.RT.KB.Doc(id); ok {
		title = d.Title
	}
	err := c.RT.KB.Delete(r.Context(), id)
	c.audit(s, r, "kb.delete", title, "", err)
	if errors.Is(err, rag.ErrDocNotFound) {
		writeErr(w, 404, err)
		return
	}
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request, c *call) {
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
	hits, err := c.RT.KB.Search(r.Context(), req.Query, rag.SearchOptions{TopK: req.TopK, Mode: req.Mode})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "durationMs": time.Since(start).Milliseconds()})
}

func (s *Server) promptAdd(w http.ResponseWriter, r *http.Request, c *call) {
	var v prompt.Version
	if err := decode(r, &v); err != nil {
		writeErr(w, 400, err)
		return
	}
	err := c.RT.Prompts.AddVersion(r.PathValue("id"), v)
	c.audit(s, r, "prompt.add_version", r.PathValue("id"), v.Version, err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) promptActive(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Version string `json:"version"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	err := c.RT.Prompts.SetActive(r.PathValue("id"), req.Version)
	c.audit(s, r, "prompt.publish", r.PathValue("id"), req.Version, err)
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) workflowRun(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := c.RT.Workflows.Start(r.Context(), r.PathValue("id"), req.Inputs, "manual:"+actorName(c.P.User))
	c.audit(s, r, "workflow.run", r.PathValue("id"), "", err)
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

func (s *Server) workflowGet(w http.ResponseWriter, r *http.Request, c *call) {
	run, ok := c.RT.Workflows.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, workflow.ErrNotFound)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) workflowApprove(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := c.RT.Workflows.Approve(r.Context(), r.PathValue("id"), req.Approve, req.Note)
	action := "workflow.reject"
	if req.Approve {
		action = "workflow.approve"
	}
	c.audit(s, r, action, r.PathValue("id"), req.Note, err)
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
	ws := r.URL.Query().Get("workspace")
	if ws == "" {
		ws = auth.DefaultWorkspace
	}
	if _, ok := s.App.Auth.Workspace(ws); !ok {
		writeErr(w, 404, errors.New("工作空间不存在"))
		return
	}
	rt, err := s.App.Runtime(r.Context(), ws)
	if err != nil {
		authErr(w, err)
		return
	}
	run, err := rt.Workflows.Start(r.Context(), r.PathValue("id"), inputs, "webhook")
	s.App.Audit.Write(r.Context(), audit.Entry{Workspace: ws, ActorID: "webhook", Actor: "webhook", Action: "workflow.webhook", Target: r.PathValue("id"), IP: clientIP(r), Result: resultOf(err)})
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

func (s *Server) evalCases(w http.ResponseWriter, r *http.Request, c *call) {
	cases, err := s.loadCases(r.URL.Query().Get("set"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, cases)
}

func (s *Server) evalRun(w http.ResponseWriter, r *http.Request, c *call) {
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
		sums = append(sums, eval.Run(r.Context(), c.RT.Agent, cases, v))
	}
	writeJSON(w, 200, map[string]any{"summaries": sums, "markdown": eval.Compare(sums)})
}

func (s *Server) evalRetrieval(w http.ResponseWriter, r *http.Request, c *call) {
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
	res, err := eval.Retrieval(r.Context(), c.RT.KB, cases, req.K)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) traces(w http.ResponseWriter, r *http.Request, c *call) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	writeJSON(w, 200, c.RT.Traces.Recent(limit, r.URL.Query().Get("kind")))
}

func (s *Server) traceGet(w http.ResponseWriter, r *http.Request, c *call) {
	rec, ok := c.RT.Traces.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, errors.New("运行记录不存在"))
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, c *call) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 {
		hours = 24 * 7
	}
	writeJSON(w, 200, c.RT.Traces.Summary(time.Now().Add(-time.Duration(hours)*time.Hour)))
}

func resultOf(err error) string {
	if err != nil {
		return "failed"
	}
	return "ok"
}

// jobs 返回定时任务。定时任务运行在默认空间，其他空间看到的是空列表。
func (s *Server) jobs(w http.ResponseWriter, r *http.Request, c *call) {
	if c.WS != auth.DefaultWorkspace || s.App.Scheduler == nil {
		writeJSON(w, 200, []any{})
		return
	}
	writeJSON(w, 200, s.App.Scheduler.Jobs())
}
