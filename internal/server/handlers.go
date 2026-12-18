package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/docparse"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// 空间级接口：都在调用者当前工作空间的运行环境里执行。

func (s *Server) info(w http.ResponseWriter, r *http.Request, c *call) {
	a := s.App
	writeJSON(w, 200, map[string]any{
		"mock":       app.IsMockModel(c.RT.Model),
		"model":      c.RT.Model.Name(),
		"kb":         c.RT.KB.Info(),
		"connectors": a.Connectors(),
		"tools":      len(c.RT.Tools.List()),
		"agents":     len(c.RT.Agent.ListProfiles()),
		"workflows":  len(c.RT.Workflows.List()),
		"timezone":   a.Loc.String(),
		"workspace":  c.WS,
		"role":       c.Role,
		"storage":    a.Store.Name(),
		// 向量模型退回哈希向量的原因、换模型后的重建进度：侧栏据此提示
		"embedFallback": a.EmbedFallback() != "",
		"frameworks":    s.pyOnline(r.Context()),
		"reindexing":    func() bool { p := a.ReindexStatus(); return p != nil && p.Running }(),
	})
}

type chatReq struct {
	Agent         string       `json:"agent"`
	Question      string       `json:"question"`
	History       []agent.Turn `json:"history"`
	PromptVersion string       `json:"promptVersion"`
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
	_, err := c.RT.Agent.Chat(c.toolCtx(r), agent.Input{Agent: req.Agent, Question: req.Question, History: req.History, PromptVersion: req.PromptVersion}, stream.send)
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
	if _, err := c.RT.Agent.Confirm(c.toolCtx(r), r.PathValue("id"), req.Approve, stream.send); err != nil && !errors.Is(err, context.Canceled) {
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
	// 差评自动进入「待补评测」清单，补上期望结果后进评测集，防止同样的问题再犯
	if rec, ok := c.RT.Traces.GetCtx(r.Context(), r.PathValue("id")); ok && req.Score < 0 && rec.Kind == "chat" {
		if _, _, err := s.addFeedbackCase(r.Context(), c.WS, rec, actorName(c.P.User)); err != nil {
			slog.Warn("差评加入待补评测失败", "err", err)
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) kbDocs(w http.ResponseWriter, r *http.Request, c *call) {
	docs, err := c.RT.KB.VisibleDocuments(r.Context())
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"documents": docs, "info": c.RT.KB.Info()})
}

func (s *Server) kbAdd(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Title  string      `json:"title"`
		Source string      `json:"source"`
		Text   string      `json:"text"`
		Tags   []string    `json:"tags"`
		Access *rag.Access `json:"access"` // 可选：导入时就限制可见范围
		Topics []string    `json:"topics"` // 可选：导入时就设置分类
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if _, err := rag.NormalizeTopics(req.Topics); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Access != nil {
		if _, err := req.Access.Normalize(); err != nil {
			writeErr(w, 400, err)
			return
		}
	}
	doc, err := c.RT.KB.Ingest(r.Context(), req.Title, req.Source, req.Text, req.Tags)
	if err == nil {
		doc, err = s.applyAccess(r, c, doc, req.Access)
	}
	if err == nil {
		doc, err = s.applyTopics(r, c, doc, req.Topics)
	}
	detail := req.Source
	if doc.Redacted > 0 {
		detail = strings.TrimPrefix(fmt.Sprintf("%s，自动遮盖 %d 处疑似密码/密钥", req.Source, doc.Redacted), "，")
	}
	c.audit(s, r, "kb.add", req.Title, detail, err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

func (s *Server) kbUpload(w http.ResponseWriter, r *http.Request, c *call) {
	r.Body = http.MaxBytesReader(w, r.Body, docparse.MaxSize+1<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, fmt.Errorf("请上传 %s 文件（不超过 %d MB）", strings.Join(docparse.Exts, " / "), docparse.MaxSize>>20))
		return
	}
	defer file.Close()
	name := path.Base(header.Filename)
	if !docparse.Supported(name) {
		writeErr(w, 400, docparse.ErrUnsupported)
		return
	}
	data, err := io.ReadAll(file)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	parsed, err := docparse.Parse(r.Context(), name, data)
	if err != nil {
		c.audit(s, r, "kb.upload", name, fmt.Sprintf("%d 字节", len(data)), err)
		writeErr(w, 400, err)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = parsed.Title
	}
	if title == "" {
		title = strings.TrimSuffix(name, path.Ext(name))
	}
	topics, err := rag.NormalizeTopics(strings.FieldsFunc(r.FormValue("topics"), func(r rune) bool { return r == ',' || r == '，' || r == ' ' }))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	var access *rag.Access
	if v := strings.TrimSpace(r.FormValue("access")); v != "" {
		access = &rag.Access{}
		if err := json.Unmarshal([]byte(v), access); err != nil {
			writeErr(w, 400, errors.New("可见范围格式不对"))
			return
		}
		if _, err := access.Normalize(); err != nil {
			writeErr(w, 400, err)
			return
		}
	}
	doc, err := c.RT.KB.Ingest(r.Context(), title, "upload/"+name, parsed.Text, nil)
	if err == nil {
		doc, err = s.applyAccess(r, c, doc, access)
	}
	if err == nil {
		doc, err = s.applyTopics(r, c, doc, topics)
	}
	detail := fmt.Sprintf("%s，%d 字节，%d 字", parsed.Kind, len(data), utf8.RuneCountInString(parsed.Text))
	if doc.Redacted > 0 {
		detail += fmt.Sprintf("，自动遮盖 %d 处疑似密码/密钥", doc.Redacted)
	}
	c.audit(s, r, "kb.upload", name, detail, err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, doc)
}

// applyAccess 在导入后立即设置可见范围（导入时选了「仅部分人可见」）。
func (s *Server) applyAccess(r *http.Request, c *call, doc rag.Document, a *rag.Access) (rag.Document, error) {
	if a == nil || !a.Restricted() {
		return doc, nil
	}
	a.UpdatedBy = actorName(c.P.User)
	got, err := c.RT.KB.SetAccess(r.Context(), doc.ID, *a)
	if err != nil {
		return doc, err
	}
	doc.Access = &got
	return doc, nil
}

// applyTopics 在导入后设置分类（和已有的补充分类合并，重新导入同一文档不会丢掉管理员加过的分类）。
func (s *Server) applyTopics(r *http.Request, c *call, doc rag.Document, topics []string) (rag.Document, error) {
	if len(topics) > 0 {
		merged := append(c.RT.KB.ExtraTopics(doc.ID), topics...)
		if _, err := c.RT.KB.SetTopics(r.Context(), doc.ID, merged); err != nil {
			return doc, err
		}
	}
	doc.Topics, doc.Extra = c.RT.KB.TopicsOf(doc), c.RT.KB.ExtraTopics(doc.ID)
	return doc, nil
}

// kbSetAccess 设置文档的可见范围（空间管理员）。minRole 和 users 都为空表示对所有人可见。
func (s *Server) kbSetAccess(w http.ResponseWriter, r *http.Request, c *call) {
	var req rag.Access
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	id := r.PathValue("id")
	title := id
	if d, ok := c.RT.KB.Doc(id); ok {
		title = d.Title
	}
	req.UpdatedBy = actorName(c.P.User)
	a, err := c.RT.KB.SetAccess(r.Context(), id, req)
	shown := a
	if err != nil {
		shown = req // 失败时记录请求的内容
	}
	detail := "所有人可见"
	if shown.Restricted() {
		detail = accessText(shown)
	}
	c.audit(s, r, "kb.access", title, detail, err)
	switch {
	case errors.Is(err, rag.ErrDocNotFound):
		writeErr(w, 404, err)
	case err != nil:
		writeErr(w, 400, err)
	default:
		writeJSON(w, 200, a)
	}
}

// kbSetTopics 修改文档补充的分类（智能体按分类限定知识范围）。
func (s *Server) kbSetTopics(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Topics []string `json:"topics"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	id := r.PathValue("id")
	d, ok := c.RT.KB.Doc(id)
	if !ok || !c.RT.KB.CanSee(r.Context(), id) {
		writeErr(w, 404, rag.ErrDocNotFound)
		return
	}
	topics, err := c.RT.KB.SetTopics(r.Context(), id, req.Topics)
	detail := strings.Join(req.Topics, "、")
	if err == nil {
		detail = strings.Join(topics, "、")
	}
	if detail == "" {
		detail = "清除补充的分类"
	}
	c.audit(s, r, "kb.topics", d.Title, detail, err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	d.Topics, d.Extra = c.RT.KB.TopicsOf(d), topics
	writeJSON(w, 200, map[string]any{"topics": d.Topics, "extraTopics": d.Extra})
}

func accessText(a rag.Access) string {
	var parts []string
	switch a.MinRole {
	case "member":
		parts = append(parts, "成员及以上")
	case "admin":
		parts = append(parts, "仅管理员")
	}
	if len(a.Users) > 0 {
		parts = append(parts, "指定人员："+strings.Join(a.Users, "、"))
	}
	if a.MinRole == "" {
		parts = append(parts, "管理员")
	}
	return strings.Join(parts, "；")
}

func (s *Server) kbDelete(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	if !c.RT.KB.CanSee(r.Context(), id) {
		writeErr(w, 404, rag.ErrDocNotFound)
		return
	}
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
		Async  bool              `json:"async"` // 立即返回，后台执行；前端轮询 /api/workflow-runs/{id} 看进度
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := c.RT.Workflows.StartWith(r.Context(), r.PathValue("id"), req.Inputs, "manual:"+actorName(c.P.User), req.Async)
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
		Async   bool   `json:"async"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := c.RT.Workflows.ApproveWith(r.Context(), r.PathValue("id"), req.Approve, req.Note, req.Async)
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

// hook 让业务系统用事件触发工作流（例如工单系统新建工单时回调）。
// 令牌可以是流程自己的 Webhook 令牌（在编辑器里生成），也可以是全局 HOOK_TOKEN（能触发所有流程）。
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("workspace")
	if ws == "" {
		ws = auth.DefaultWorkspace
	}
	given := r.Header.Get("X-Hook-Token")
	if given == "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			given = strings.TrimPrefix(h, "Bearer ")
		}
	}
	if _, ok := s.App.Auth.Workspace(ws); !ok || given == "" {
		writeErr(w, 401, errors.New("Webhook 令牌不正确"))
		return
	}
	rt, err := s.App.Runtime(r.Context(), ws)
	if err != nil {
		authErr(w, err)
		return
	}
	global := s.App.Cfg.HookToken
	okGlobal := global != "" && subtle.ConstantTimeCompare([]byte(given), []byte(global)) == 1
	if !okGlobal && !rt.Workflows.CheckWebhook(r.PathValue("id"), given) {
		writeErr(w, 401, errors.New("Webhook 令牌不正确"))
		return
	}
	var inputs map[string]string
	if r.ContentLength != 0 {
		if err := decode(r, &inputs); err != nil {
			writeErr(w, 400, err)
			return
		}
	}
	run, err := rt.Workflows.Start(r.Context(), r.PathValue("id"), inputs, "webhook")
	s.App.Audit.Write(r.Context(), audit.Entry{Workspace: ws, ActorID: "webhook", Actor: "webhook", Action: "workflow.webhook", Target: r.PathValue("id"), IP: clientIP(r), Result: resultOf(err)})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 202, map[string]string{"runId": run.ID, "status": run.Status})
}

func (s *Server) loadCases(ctx context.Context, ws, name string) ([]eval.Case, error) {
	if name == "" {
		name = "default"
	}
	if name == FeedbackSet {
		cases, err := s.feedbackEvalCases(ctx, ws)
		if err == nil && len(cases) == 0 {
			err = errors.New("评测集 feedback 还没有用例：先在「待补评测」里给差评补上期望结果")
		}
		return cases, err
	}
	if strings.ContainsAny(name, `/\.`) {
		return nil, errors.New("评测集名称不合法")
	}
	return eval.LoadCases(s.App.Path("evals", name+".yaml"))
}

func (s *Server) evalCases(w http.ResponseWriter, r *http.Request, c *call) {
	cases, err := s.loadCases(r.Context(), c.WS, r.URL.Query().Get("set"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, cases)
}

func (s *Server) traces(w http.ResponseWriter, r *http.Request, c *call) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	f := trace.Filter{Kind: q.Get("kind"), Status: q.Get("status"), Keyword: q.Get("q"), Limit: limit}
	if h, _ := strconv.Atoi(q.Get("hours")); h > 0 {
		f.Since = time.Now().Add(-time.Duration(h) * time.Hour)
	}
	f.Feedback, _ = strconv.Atoi(q.Get("feedback"))
	out := c.RT.Traces.SearchCtx(r.Context(), f)
	if out == nil {
		out = []trace.Record{}
	}
	writeJSON(w, 200, out)
}

func (s *Server) traceGet(w http.ResponseWriter, r *http.Request, c *call) {
	rec, ok := c.RT.Traces.GetCtx(r.Context(), r.PathValue("id"))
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
	writeJSON(w, 200, c.RT.Traces.SummaryCtx(r.Context(), time.Now().Add(-time.Duration(hours)*time.Hour)))
}

func resultOf(err error) string {
	if err != nil {
		return "failed"
	}
	return "ok"
}

// jobs 返回本空间的定时任务。
func (s *Server) jobs(w http.ResponseWriter, r *http.Request, c *call) {
	if s.App.Scheduler == nil {
		writeJSON(w, 200, []any{})
		return
	}
	writeJSON(w, 200, s.App.Scheduler.JobsOf(c.WS))
}
