package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/settings"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"time"
)

// modelView 是返回给界面的模型配置：密钥只给“已设置（…尾号）”提示。
type modelView struct {
	settings.Model
	APIKeyHint      string `json:"apiKeyHint"`
	EmbedAPIKeyHint string `json:"embedApiKeyHint"`
	RerankKeyHint   string `json:"rerankApiKeyHint"`
	Source          string `json:"source"` // ui | env
	Running         string `json:"running"`
	RunningEmbedder string `json:"runningEmbedder"`
	EmbedPending    bool   `json:"embedPending"`
	// EmbedFallback 是启动时保存的向量模型不可用、临时退回哈希向量的原因
	EmbedFallback string               `json:"embedFallback,omitempty"`
	Reindex       *app.ReindexProgress `json:"reindex,omitempty"`
	Providers     map[string]string    `json:"providers"`
}

func (s *Server) modelView() modelView {
	a := s.App
	m := a.ActiveModel()
	emb := a.CurrentEmbedder()
	return modelView{
		Model:           m,
		APIKeyHint:      secret.Hint(m.APIKey),
		EmbedAPIKeyHint: secret.Hint(m.EmbedAPIKey),
		RerankKeyHint:   secret.Hint(m.RerankAPIKey),
		Source:          a.ModelSource(),
		Running:         a.Model.Name(),
		RunningEmbedder: fmt.Sprintf("%s（%d 维）", emb.Name(), emb.Dimension()),
		EmbedPending:    a.EmbedderPending(),
		EmbedFallback:   a.EmbedFallback(),
		Reindex:         a.ReindexStatus(),
		Providers:       settings.Providers,
	}
}

func settingsErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrInvalid), errors.Is(err, app.ErrEmbedder), errors.Is(err, app.ErrModelCheck):
		writeErr(w, 400, err)
	case errors.Is(err, store.ErrNotFound), errors.Is(err, os.ErrNotExist):
		writeErr(w, 404, errors.New("不存在"))
	default:
		authErr(w, err)
	}
}

func (s *Server) getModel(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, s.modelView())
}

func (s *Server) saveModel(w http.ResponseWriter, r *http.Request, c *call) {
	var in settings.ModelInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	m, err := s.App.Settings.Resolve(in, s.App.ActiveModel())
	if err == nil {
		err = s.App.ApplyModel(r.Context(), m, actorName(c.P.User))
	}
	detail := fmt.Sprintf("%s / %s，向量 %s", m.Provider, m.Model, m.EmbedModel)
	if in.APIKey != nil {
		detail += "，更换了 API Key"
	}
	c.audit(s, r, "settings.model", m.Provider, detail, err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.modelView())
}

func (s *Server) resetModel(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.App.ResetModel(r.Context())
	c.audit(s, r, "settings.model_reset", "env", "改回使用环境变量", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.modelView())
}

// retryEmbedder 重新检查保存的向量模型，能用就切换过去（启动时退回了哈希向量的情况）。
func (s *Server) retryEmbedder(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.App.RetryEmbedder(r.Context())
	c.audit(s, r, "settings.embedder_retry", s.App.ActiveModel().EmbedModel, "", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.modelView())
}

func (s *Server) testModel(w http.ResponseWriter, r *http.Request, c *call) {
	var in settings.ModelInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	m, err := s.App.Settings.Resolve(in, s.App.ActiveModel())
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, app.TestModel(r.Context(), m))
}

// varView 是返回给界面的变量：加密变量不返回值。
type varView struct {
	settings.Var
	Value string `json:"value,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

func (s *Server) connectorsBody() map[string]any {
	vars := []varView{}
	for _, v := range s.App.Settings.Vars() {
		vv := varView{Var: v}
		if v.Secret {
			vv.Hint = secret.Hint(v.Value)
			if vv.Hint == "" {
				vv.Hint = "（空）"
			}
		} else {
			vv.Value = v.Value
		}
		vars = append(vars, vv)
	}
	return map[string]any{"connectors": s.App.ConnectorStatuses(), "vars": vars, "example": connectorExample}
}

func (s *Server) listConnectors(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) reloadConnectors(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.App.ReloadConnectors(r.Context())
	c.audit(s, r, "connector.reload", "", "", err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) saveConnector(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Spec string `json:"spec"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	editing := r.PathValue("name")
	action := "connector.create"
	if editing != "" {
		action = "connector.update"
		found := false
		for _, uc := range s.App.Settings.Connectors() {
			found = found || uc.Name == editing
		}
		if !found {
			writeErr(w, 404, errors.New("只能修改在界面里添加的连接器；connectors.yaml 里的请改文件后点“重新加载”"))
			return
		}
	}
	conn, err := s.App.CheckConnectorSpec(req.Spec, editing)
	if err != nil {
		c.audit(s, r, action, conn.Name, err.Error(), err)
		writeErr(w, 400, err)
		return
	}
	err = s.App.Settings.SaveConnector(r.Context(), settings.Connector{Name: conn.Name, Spec: strings.TrimSpace(req.Spec) + "\n"}, actorName(c.P.User))
	if err == nil {
		err = s.App.ReloadConnectors(r.Context())
	}
	c.audit(s, r, action, conn.Name, fmt.Sprintf("%d 个接口", len(conn.Tools)), err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) deleteConnector(w http.ResponseWriter, r *http.Request, c *call) {
	name := r.PathValue("name")
	err := s.App.Settings.DeleteConnector(r.Context(), name)
	if err == nil {
		_ = s.App.Settings.SetDisabled(r.Context(), name, false)
		err = s.App.ReloadConnectors(r.Context())
	}
	c.audit(s, r, "connector.delete", name, "", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) enableConnector(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	name := r.PathValue("name")
	known := false
	for _, st := range s.App.ConnectorStatuses() {
		known = known || st.Name == name
	}
	if !known {
		writeErr(w, 404, errors.New("连接器不存在"))
		return
	}
	err := s.App.Settings.SetDisabled(r.Context(), name, !req.Enabled)
	if err == nil {
		err = s.App.ReloadConnectors(r.Context())
	}
	action := "connector.disable"
	if req.Enabled {
		action = "connector.enable"
	}
	c.audit(s, r, action, name, "", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) testConnector(w http.ResponseWriter, r *http.Request, c *call) {
	res, err := s.App.TestConnector(r.Context(), r.PathValue("name"))
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) setVar(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Value  *string `json:"value"`
		Secret bool    `json:"secret"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	name := r.PathValue("name")
	err := s.App.Settings.SetVar(r.Context(), name, req.Value, req.Secret, actorName(c.P.User))
	if err == nil {
		err = s.App.ReloadConnectors(r.Context())
	}
	detail := "修改了值"
	if req.Value == nil {
		detail = "值不变"
	}
	if req.Secret {
		detail += "（加密保存）"
	}
	c.audit(s, r, "settings.var", name, detail, err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

func (s *Server) deleteVar(w http.ResponseWriter, r *http.Request, c *call) {
	name := r.PathValue("name")
	err := s.App.Settings.DeleteVar(r.Context(), name)
	if err == nil {
		err = s.App.ReloadConnectors(r.Context())
	}
	c.audit(s, r, "settings.var_delete", name, "", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	writeJSON(w, 200, s.connectorsBody())
}

const connectorExample = `name: crm
description: 客户管理系统
base_url: ${CRM_URL}
enabled: ${CRM_URL}
headers:
  Authorization: Bearer ${CRM_TOKEN}
timeout: 15s
tools:
  - name: crm_customer_get
    description: 按客户编号查询客户资料和负责人
    method: GET
    path: /customers/{id}
    params:
      id: {type: string, description: 客户编号, required: true}
  - name: crm_followup_add
    description: 给客户添加一条跟进记录
    method: POST
    path: /customers/{id}/followups
    risk: write
    params:
      id: {type: string, description: 客户编号, required: true}
      content: {type: string, description: 跟进内容, required: true}
`

// ---- 空间自己的对话模型（空间管理员） ----

type wsModelView struct {
	Custom     bool              `json:"custom"` // 是否单独配置了
	Provider   string            `json:"provider,omitempty"`
	BaseURL    string            `json:"baseUrl,omitempty"`
	Model      string            `json:"model,omitempty"`
	APIKeyHint string            `json:"apiKeyHint,omitempty"`
	UpdatedAt  string            `json:"updatedAt,omitempty"`
	UpdatedBy  string            `json:"updatedBy,omitempty"`
	Running    string            `json:"running"`  // 本空间正在用的
	Platform   string            `json:"platform"` // 平台默认的
	Providers  map[string]string `json:"providers"`
}

func (s *Server) wsModelView(r *http.Request, c *call) (wsModelView, error) {
	v := wsModelView{Running: c.RT.Model.Name(), Platform: s.App.Model.Name(), Providers: settings.Providers}
	m, err := s.App.Settings.WorkspaceModel(r.Context(), c.WS)
	if err != nil || m == nil {
		return v, err
	}
	v.Custom, v.Provider, v.BaseURL, v.Model, v.APIKeyHint, v.UpdatedBy = true, m.Provider, m.BaseURL, m.Model, secret.Hint(m.APIKey), m.UpdatedBy
	if !m.UpdatedAt.IsZero() {
		v.UpdatedAt = m.UpdatedAt.Format(time.RFC3339)
	}
	return v, nil
}

func (s *Server) getWSModel(w http.ResponseWriter, r *http.Request, c *call) {
	v, err := s.wsModelView(r, c)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) saveWSModel(w http.ResponseWriter, r *http.Request, c *call) {
	var in settings.ModelInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	cur, err := s.App.Settings.WorkspaceModel(r.Context(), c.WS)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	m, err := settings.ResolveChat(in, cur)
	if err == nil {
		err = s.App.ApplyWorkspaceModel(r.Context(), c.WS, &m, actorName(c.P.User))
	}
	c.audit(s, r, "workspace.model", c.WS, strings.TrimPrefix(m.Provider+":"+m.Model, ":"), err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	s.getWSModel(w, r, c)
}

func (s *Server) resetWSModel(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.App.ApplyWorkspaceModel(r.Context(), c.WS, nil, actorName(c.P.User))
	c.audit(s, r, "workspace.model_reset", c.WS, "改回跟随平台", err)
	if err != nil {
		settingsErr(w, err)
		return
	}
	s.getWSModel(w, r, c)
}
