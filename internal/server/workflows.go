package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/automation"
	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// 工作流编辑器用的接口：增删改、版本、模板、试运行、单步调试、YAML 导入导出、Webhook 令牌。

func workflowErr(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, workflow.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, workflow.ErrConflict), errors.Is(err, workflow.ErrExists):
		code = http.StatusConflict
	}
	writeErr(w, code, err)
}

// checkSchedule 校验定时规则；规则在 automation 包里，workflow 包不依赖它。
func checkSchedule(d workflow.Definition) error {
	if strings.TrimSpace(d.Schedule) == "" {
		return nil
	}
	_, err := automation.Parse(d.Schedule)
	return err
}

func (s *Server) workflowDef(w http.ResponseWriter, r *http.Request, c *call) {
	d, ok := c.RT.Workflows.Def(r.PathValue("id"))
	if !ok {
		workflowErr(w, workflow.ErrNotFound)
		return
	}
	writeJSON(w, 200, d)
}

type workflowSaveReq struct {
	Definition  workflow.Definition `json:"definition"`
	BaseVersion int                 `json:"baseVersion"`
	Note        string              `json:"note"`
	// 新建时可以只给模板 id，按模板复制一份
	Template string `json:"template"`
}

func (s *Server) workflowCreate(w http.ResponseWriter, r *http.Request, c *call) {
	var req workflowSaveReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	d := req.Definition
	if req.Template != "" {
		var tpl *workflow.Definition
		for _, t := range c.RT.Workflows.Templates() {
			if t.ID == req.Template {
				t := t
				tpl = &t
			}
		}
		if tpl == nil {
			writeErr(w, 404, errors.New("模板不存在"))
			return
		}
		id, name := d.ID, d.Name
		d = *tpl
		d.ID, d.Name = id, name
		if d.Name == "" {
			d.Name = tpl.Name + "（副本）"
		}
	}
	if err := checkSchedule(d); err != nil {
		writeErr(w, 400, err)
		return
	}
	d.Note = firstNonEmptyStr(req.Note, "新建")
	saved, err := c.RT.Workflows.Save(r.Context(), d, actorName(c.P.User), 0, true)
	c.audit(s, r, "workflow.create", d.ID, d.Note, err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 201, saved)
}

func (s *Server) workflowUpdate(w http.ResponseWriter, r *http.Request, c *call) {
	var req workflowSaveReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	d := req.Definition
	d.ID = r.PathValue("id")
	if err := checkSchedule(d); err != nil {
		writeErr(w, 400, err)
		return
	}
	d.Note = req.Note
	saved, err := c.RT.Workflows.Save(r.Context(), d, actorName(c.P.User), req.BaseVersion, false)
	c.audit(s, r, "workflow.update", d.ID, "版本 "+strconv.Itoa(saved.Version)+" "+req.Note, err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, saved)
}

func (s *Server) workflowDelete(w http.ResponseWriter, r *http.Request, c *call) {
	restored, err := c.RT.Workflows.Delete(r.Context(), r.PathValue("id"))
	c.audit(s, r, "workflow.delete", r.PathValue("id"), "", err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "restoredBuiltin": restored})
}

func (s *Server) workflowVersions(w http.ResponseWriter, r *http.Request, c *call) {
	list, err := c.RT.Workflows.Versions(r.Context(), r.PathValue("id"))
	if err != nil {
		workflowErr(w, err)
		return
	}
	// 列表只给概要，完整定义按版本取
	type item struct {
		Version   int    `json:"version"`
		Note      string `json:"note,omitempty"`
		UpdatedBy string `json:"updatedBy,omitempty"`
		UpdatedAt any    `json:"updatedAt,omitempty"`
		Steps     int    `json:"steps"`
	}
	out := make([]item, 0, len(list))
	for _, d := range list {
		out = append(out, item{Version: d.Version, Note: d.Note, UpdatedBy: d.UpdatedBy, UpdatedAt: d.UpdatedAt, Steps: len(d.Steps)})
	}
	writeJSON(w, 200, out)
}

func (s *Server) workflowVersion(w http.ResponseWriter, r *http.Request, c *call) {
	v, err := strconv.Atoi(r.PathValue("v"))
	if err != nil {
		writeErr(w, 400, errors.New("版本号不合法"))
		return
	}
	d, err := c.RT.Workflows.Version(r.Context(), r.PathValue("id"), v)
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) workflowRestore(w http.ResponseWriter, r *http.Request, c *call) {
	v, err := strconv.Atoi(r.PathValue("v"))
	if err != nil {
		writeErr(w, 400, errors.New("版本号不合法"))
		return
	}
	d, err := c.RT.Workflows.Restore(r.Context(), r.PathValue("id"), v, actorName(c.P.User))
	c.audit(s, r, "workflow.restore", r.PathValue("id"), "恢复到版本 "+r.PathValue("v"), err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) workflowTestRun(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Definition workflow.Definition `json:"definition"`
		Inputs     map[string]string   `json:"inputs"`
		Async      bool                `json:"async"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	run, err := c.RT.Workflows.TestRunWith(r.Context(), req.Definition, req.Inputs, "test:"+actorName(c.P.User), req.Async)
	c.audit(s, r, "workflow.test", req.Definition.ID, "", err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) workflowDebugStep(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Definition workflow.Definition `json:"definition"`
		Step       string              `json:"step"`
		Inputs     map[string]string   `json:"inputs"`
		Context    map[string]any      `json:"context"` // 前面步骤的模拟输出：步骤 id → 输出
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	res, err := c.RT.Workflows.DebugStep(r.Context(), req.Definition, req.Step, req.Inputs, req.Context)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) workflowValidate(w http.ResponseWriter, r *http.Request, c *call) {
	var d workflow.Definition
	if err := decode(r, &d); err != nil {
		writeErr(w, 400, err)
		return
	}
	err := workflow.Validate(d)
	if err == nil {
		err = checkSchedule(d)
	}
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) workflowExportYAML(w http.ResponseWriter, r *http.Request, c *call) {
	d, ok := c.RT.Workflows.Def(r.PathValue("id"))
	if !ok {
		workflowErr(w, workflow.ErrNotFound)
		return
	}
	y, err := workflow.ToYAML(d)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]string{"yaml": y})
}

func (s *Server) workflowParseYAML(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		YAML string `json:"yaml"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	d, err := workflow.FromYAML(req.YAML)
	if err == nil {
		err = checkSchedule(d)
	}
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) workflowWebhookOn(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	token, err := c.RT.Workflows.EnableWebhook(r.Context(), id, actorName(c.P.User))
	c.audit(s, r, "workflow.webhook.enable", id, "", err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{
		"token": token,
		"path":  "/api/hooks/" + id + "?workspace=" + c.WS,
	})
}

func (s *Server) workflowWebhookOff(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	err := c.RT.Workflows.DisableWebhook(r.Context(), id)
	c.audit(s, r, "workflow.webhook.disable", id, "", err)
	if err != nil {
		workflowErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
