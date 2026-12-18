package settings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 工作空间自己的对话模型：不同部门可以用不同的模型（例如财务空间用私有部署的模型）。
// 只覆盖对话模型；向量模型和知识库索引是平台统一的，不在这里配置。
// 存在该空间名下（kind=setting, id=model），API Key 同样加密保存。

// WorkspaceModel 返回空间自己的对话模型配置；没有配置时返回 nil（跟随平台配置）。
func (s *Service) WorkspaceModel(ctx context.Context, ws string) (*Model, error) {
	var rec modelRecord
	switch err := s.st.Get(ctx, kindSetting, ws, idModel, &rec); {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	m := rec.Model
	key, err := s.box.Unseal(wsKeyLabel(ws), rec.APIKeySealed)
	if err != nil {
		return nil, fmt.Errorf("读取空间 %s 的模型配置: %w", ws, err)
	}
	m.APIKey = key
	return &m, nil
}

// ResolveChat 检查空间对话模型的输入（只看对话部分），APIKey 为 nil 时沿用 cur 里的密钥。
func ResolveChat(in ModelInput, cur *Model) (Model, error) {
	m := Model{Provider: strings.TrimSpace(in.Provider), BaseURL: strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"), Model: strings.TrimSpace(in.Model)}
	if cur != nil && cur.Provider == m.Provider {
		m.APIKey = cur.APIKey
	}
	if in.APIKey != nil {
		m.APIKey = strings.TrimSpace(*in.APIKey)
	}
	def, ok := Providers[m.Provider]
	if !ok {
		return m, invalid("不支持的模型服务 %q", m.Provider)
	}
	if m.Provider == "mock" {
		return Model{Provider: "mock"}, nil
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
	return m, nil
}

// SaveWorkspaceModel 保存空间自己的对话模型。
func (s *Service) SaveWorkspaceModel(ctx context.Context, ws string, m Model, by string) error {
	m.UpdatedAt, m.UpdatedBy = time.Now().UTC(), by
	m.EmbedModel, m.EmbedBaseURL, m.EmbedAPIKey, m.EmbedDim = "", "", "", 0
	m.RerankModel, m.RerankBaseURL, m.RerankAPIKey = "", "", ""
	rec := modelRecord{Model: m}
	var err error
	if rec.APIKeySealed, err = s.box.Seal(wsKeyLabel(ws), m.APIKey); err != nil {
		return err
	}
	return s.st.Put(ctx, kindSetting, ws, idModel, rec)
}

// ClearWorkspaceModel 删除空间自己的模型配置，改回跟随平台。
func (s *Service) ClearWorkspaceModel(ctx context.Context, ws string) error {
	return s.st.Delete(ctx, kindSetting, ws, idModel)
}

func wsKeyLabel(ws string) string { return "ws." + ws + ".model.apiKey" }
