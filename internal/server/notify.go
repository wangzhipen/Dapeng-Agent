package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/notify"
)

// notifyList 返回本空间的通知渠道和可订阅的事件。成员也能看（编辑工作流的「发送通知」节点时要选渠道），不含地址和密钥。
func (s *Server) notifyList(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, map[string]any{"channels": c.RT.Notify.List(), "events": notify.Events})
}

func notifyStatus(err error) int {
	switch {
	case errors.Is(err, notify.ErrNotFound):
		return 404
	case errors.Is(err, notify.ErrInvalid):
		return 400
	}
	return 500
}

func (s *Server) notifySave(w http.ResponseWriter, r *http.Request, c *call) {
	var in notify.Input
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, err)
		return
	}
	id := r.PathValue("id")
	ch, err := c.RT.Notify.Save(r.Context(), id, in, actorName(c.P.User))
	action := "notify.update"
	if id == "" {
		action = "notify.create"
	}
	detail := in.Type + "，事件：" + strings.Join(in.Events, "、")
	if in.URL != "" {
		detail += "，更换了地址"
	}
	c.audit(s, r, action, firstNonEmptyStr(ch.Name, firstNonEmptyStr(in.Name, id)), detail, err)
	if err != nil {
		writeErr(w, notifyStatus(err), err)
		return
	}
	code := 200
	if id == "" {
		code = 201
	}
	writeJSON(w, code, ch)
}

func (s *Server) notifyDelete(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	ch, _ := c.RT.Notify.Get(id)
	err := c.RT.Notify.Delete(r.Context(), id)
	c.audit(s, r, "notify.delete", firstNonEmptyStr(ch.Name, id), "", err)
	if err != nil {
		writeErr(w, notifyStatus(err), err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// notifyTest 发一条测试消息，确认机器人地址、签名和关键词设置都对。
func (s *Server) notifyTest(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	ch, ok := c.RT.Notify.Get(id)
	if !ok {
		writeErr(w, 404, notify.ErrNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	link := ""
	if s.App.Cfg.PublicURL != "" {
		link = strings.TrimRight(s.App.Cfg.PublicURL, "/") + "/#/workflows"
	}
	err := c.RT.Notify.SendTo(ctx, id, notify.Message{
		Title: "Dapeng Agent 测试消息",
		Text:  "这是一条来自 Dapeng Agent 的测试消息，收到说明「" + ch.Name + "」配置正确。\n\n> 发送人：" + actorName(c.P.User),
		Link:  link,
		Event: "test",
	})
	c.audit(s, r, "notify.test", ch.Name, "", err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
