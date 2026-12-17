package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 对话记录：每个用户在每个工作空间里各自保存，别人（包括管理员）在界面上看不到。
// 消息内容由前端在每轮结束后整体保存（包括工具调用、引用、反馈），服务端只做校验和限额。

const (
	maxConversations   = 500     // 每人每空间最多保留的对话数，超出时删掉最早的
	maxConvMessages    = 400     // 单个对话最多消息数
	maxConvBytes       = 2 << 20 // 单个对话的消息总大小
	conversationKindPf = "conv_"
)

type conversation struct {
	ID        string          `json:"id"`
	Title     string          `json:"title"`
	Agent     string          `json:"agent"`
	Pinned    bool            `json:"pinned,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	Count     int             `json:"count"`
	Preview   string          `json:"preview,omitempty"`
	Messages  json.RawMessage `json:"messages,omitempty"`
}

// convMsg 是消息里服务端关心的字段；其余字段原样保存。
type convMsg struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	RunID     string `json:"runId,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
}

func (c *call) conversations(s *Server) *store.Collection {
	return store.Of(s.App.Store, conversationKindPf+c.P.User.ID, c.WS)
}

func newConvID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "c_" + hex.EncodeToString(b)
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request, c *call) {
	all, err := store.Load[conversation](r.Context(), c.conversations(s), 0)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := make([]conversation, 0, len(all))
	for _, cv := range all {
		if q != "" && !strings.Contains(strings.ToLower(cv.Title), q) && !strings.Contains(strings.ToLower(string(cv.Messages)), q) {
			continue
		}
		cv.Messages = nil
		out = append(out, cv)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	writeJSON(w, 200, out)
}

func (s *Server) createConversation(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Agent string `json:"agent"`
		Title string `json:"title"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	known := false
	for _, p := range c.RT.Agent.ListProfiles() {
		known = known || p.ID == req.Agent
	}
	if !known {
		writeErr(w, 400, fmt.Errorf("智能体 %q 不存在", req.Agent))
		return
	}
	now := time.Now()
	cv := conversation{ID: newConvID(), Title: clip(strings.TrimSpace(req.Title), 60), Agent: req.Agent, CreatedAt: now, UpdatedAt: now, Messages: json.RawMessage("[]")}
	if cv.Title == "" {
		cv.Title = "新对话"
	}
	col := c.conversations(s)
	if err := col.Put(r.Context(), cv.ID, cv); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.trimConversations(r, col)
	writeJSON(w, 201, cv)
}

// trimConversations 超出数量上限时删除最早更新的、没有置顶的对话。
func (s *Server) trimConversations(r *http.Request, col *store.Collection) {
	all, err := store.Load[conversation](r.Context(), col, 0)
	if err != nil || len(all) <= maxConversations {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt.Before(all[j].UpdatedAt) })
	for _, cv := range all[:len(all)-maxConversations] {
		if !cv.Pinned {
			col.Delete(r.Context(), cv.ID)
		}
	}
}

func (s *Server) getConversation(w http.ResponseWriter, r *http.Request, c *call) {
	var cv conversation
	if err := c.conversations(s).Get(r.Context(), r.PathValue("id"), &cv); err != nil {
		writeErr(w, 404, errors.New("对话不存在"))
		return
	}
	writeJSON(w, 200, cv)
}

func (s *Server) updateConversation(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Title    *string         `json:"title"`
		Pinned   *bool           `json:"pinned"`
		Messages json.RawMessage `json:"messages"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConvBytes+64<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, fmt.Errorf("请求体不是合法 JSON，或对话内容超过 %d MB", maxConvBytes>>20))
		return
	}
	col := c.conversations(s)
	var cv conversation
	if err := col.Get(r.Context(), r.PathValue("id"), &cv); err != nil {
		writeErr(w, 404, errors.New("对话不存在"))
		return
	}
	if req.Title != nil {
		t := clip(strings.TrimSpace(*req.Title), 60)
		if t == "" {
			writeErr(w, 400, errors.New("标题不能为空"))
			return
		}
		cv.Title = t
	}
	if req.Pinned != nil {
		cv.Pinned = *req.Pinned
	}
	if len(req.Messages) > 0 && string(req.Messages) != "null" {
		var msgs []convMsg
		if err := json.Unmarshal(req.Messages, &msgs); err != nil {
			writeErr(w, 400, errors.New("messages 必须是消息数组"))
			return
		}
		if len(msgs) > maxConvMessages {
			writeErr(w, 400, fmt.Errorf("单个对话最多 %d 条消息，请新建对话继续", maxConvMessages))
			return
		}
		if len(req.Messages) > maxConvBytes {
			writeErr(w, 400, fmt.Errorf("对话内容超过 %d MB，请新建对话继续", maxConvBytes>>20))
			return
		}
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				writeErr(w, 400, errors.New("消息的 role 只能是 user 或 assistant"))
				return
			}
		}
		cv.Messages, cv.Count = req.Messages, len(msgs)
		cv.Preview = ""
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Content != "" {
				cv.Preview = clip(strings.Join(strings.Fields(msgs[i].Content), " "), 80)
				break
			}
		}
		// 还没起名的对话用第一个问题做标题
		if cv.Title == "新对话" && req.Title == nil {
			for _, m := range msgs {
				if m.Role == "user" && strings.TrimSpace(m.Content) != "" {
					cv.Title = clip(strings.Join(strings.Fields(m.Content), " "), 30)
					break
				}
			}
		}
	}
	cv.UpdatedAt = time.Now()
	if err := col.Put(r.Context(), cv.ID, cv); err != nil {
		writeErr(w, 500, err)
		return
	}
	cv.Messages = nil
	writeJSON(w, 200, cv)
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request, c *call) {
	col := c.conversations(s)
	var cv conversation
	if err := col.Get(r.Context(), r.PathValue("id"), &cv); err != nil {
		writeErr(w, 404, errors.New("对话不存在"))
		return
	}
	if err := col.Delete(r.Context(), cv.ID); err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// exportConversation 把对话导出成 Markdown，方便发给同事或归档。
func (s *Server) exportConversation(w http.ResponseWriter, r *http.Request, c *call) {
	var cv conversation
	if err := c.conversations(s).Get(r.Context(), r.PathValue("id"), &cv); err != nil {
		writeErr(w, 404, errors.New("对话不存在"))
		return
	}
	var msgs []struct {
		convMsg
		Citations []struct {
			N      int    `json:"n"`
			Title  string `json:"title"`
			Source string `json:"source"`
		} `json:"citations"`
		Tools []struct {
			Tool     string `json:"tool"`
			Error    string `json:"error"`
			Rejected bool   `json:"rejected"`
		} `json:"tools"`
		Error string `json:"error"`
	}
	json.Unmarshal(cv.Messages, &msgs)
	loc := s.App.Loc
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", cv.Title)
	fmt.Fprintf(&b, "- 智能体：%s\n- 创建：%s\n- 导出：%s\n- 导出人：%s\n\n", cv.Agent, cv.CreatedAt.In(loc).Format("2006-01-02 15:04"), time.Now().In(loc).Format("2006-01-02 15:04"), actorName(c.P.User))
	for _, m := range msgs {
		who := "**我**"
		if m.Role == "assistant" {
			who = "**智能体**"
		}
		fmt.Fprintf(&b, "---\n\n%s\n\n", who)
		for _, t := range m.Tools {
			state := "完成"
			switch {
			case t.Rejected:
				state = "已拒绝"
			case t.Error != "":
				state = "失败：" + t.Error
			}
			fmt.Fprintf(&b, "> 调用工具 `%s`（%s）\n\n", t.Tool, state)
		}
		if m.Content != "" {
			b.WriteString(m.Content + "\n\n")
		}
		if m.Error != "" {
			fmt.Fprintf(&b, "> 出错：%s\n\n", m.Error)
		}
		for _, ci := range m.Citations {
			fmt.Fprintf(&b, "[%d] %s（%s）  \n", ci.N, ci.Title, ci.Source)
		}
		if len(m.Citations) > 0 {
			b.WriteString("\n")
		}
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(cv.Title+".md"))
	w.Write([]byte(b.String()))
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}
