package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
)

// 线上差评进评测：用户点 👎 的回答自动进入「待补评测」清单，
// 补上期望结果（应出现的关键词、应命中的文档等）后，成为评测集 feedback 里的一条用例，
// 以后改提示词、换检索策略时一起跑，防止同样的问题再犯。

// FeedbackSet 是由线上差评转成的评测集名称。
const FeedbackSet = "feedback"

// feedbackCase 是一条待补或已补全的评测用例。
type feedbackCase struct {
	ID        string      `json:"id"` // 等于运行记录 ID
	Agent     string      `json:"agent"`
	Question  string      `json:"question"`
	Answer    string      `json:"answer"` // 当时的回答，补期望时参考
	Note      string      `json:"note,omitempty"`
	Feedback  int         `json:"feedback"`
	Status    string      `json:"status"` // pending 待补期望 | ready 已进评测集
	Expect    eval.Expect `json:"expect"`
	CreatedBy string      `json:"createdBy,omitempty"`
	CreatedAt time.Time   `json:"createdAt"`
	UpdatedBy string      `json:"updatedBy,omitempty"`
	UpdatedAt time.Time   `json:"updatedAt,omitempty"`
}

func (s *Server) feedbackCol(ws string) *store.Collection {
	return store.Of(s.App.Store, "eval_feedback", ws)
}

func (s *Server) feedbackCases(ctx context.Context, ws string) ([]feedbackCase, error) {
	out, err := store.Load[feedbackCase](ctx, s.feedbackCol(ws), 500)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, err
}

// addFeedbackCase 把一次运行加入待补评测清单；已经在清单里的不重复加。
func (s *Server) addFeedbackCase(ctx context.Context, ws string, r trace.Record, by string) (feedbackCase, bool, error) {
	col := s.feedbackCol(ws)
	var fc feedbackCase
	if err := col.Get(ctx, r.ID, &fc); err == nil {
		return fc, false, nil
	}
	fc = feedbackCase{ID: r.ID, Agent: r.Agent, Question: r.Question, Answer: r.Answer, Note: r.FeedbackNote, Feedback: r.Feedback, Status: "pending", CreatedBy: by, CreatedAt: time.Now()}
	if fc.Agent == "" {
		fc.Agent = "helpdesk"
	}
	return fc, true, col.Put(ctx, fc.ID, fc)
}

// feedbackEvalCases 返回已补全期望的用例，作为评测集 feedback。
func (s *Server) feedbackEvalCases(ctx context.Context, ws string) ([]eval.Case, error) {
	all, err := s.feedbackCases(ctx, ws)
	if err != nil {
		return nil, err
	}
	var out []eval.Case
	for _, fc := range all {
		if fc.Status == "ready" {
			out = append(out, eval.Case{ID: "fb-" + fc.ID, Agent: fc.Agent, Question: fc.Question, Expect: fc.Expect})
		}
	}
	return out, nil
}

func (s *Server) evalFeedbackList(w http.ResponseWriter, r *http.Request, c *call) {
	all, err := s.feedbackCases(r.Context(), c.WS)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, all)
}

// evalFeedbackAdd 把任意一次对话加入待补评测清单（差评会自动加入）。
func (s *Server) evalFeedbackAdd(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		TraceID string `json:"traceId"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	rec, ok := c.RT.Traces.GetCtx(r.Context(), req.TraceID)
	if !ok || rec.Kind != "chat" || strings.TrimSpace(rec.Question) == "" {
		writeErr(w, 404, errors.New("对话记录不存在"))
		return
	}
	fc, added, err := s.addFeedbackCase(r.Context(), c.WS, rec, actorName(c.P.User))
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if added {
		c.audit(s, r, "eval.feedback_add", fc.ID, truncateRunes(fc.Question, 60), nil)
	}
	writeJSON(w, 200, map[string]any{"case": fc, "added": added})
}

// evalFeedbackSave 补全期望结果，用例进入评测集 feedback。
func (s *Server) evalFeedbackSave(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Question string      `json:"question"`
		Agent    string      `json:"agent"`
		Expect   eval.Expect `json:"expect"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	col := s.feedbackCol(c.WS)
	var fc feedbackCase
	if err := col.Get(r.Context(), r.PathValue("id"), &fc); err != nil {
		writeErr(w, 404, errors.New("待补评测不存在"))
		return
	}
	e := cleanExpect(req.Expect)
	if e.Tool == "" && len(e.Keywords) == 0 && len(e.Sources) == 0 && len(e.Evidence) == 0 && !e.Citation && !e.Refuse {
		writeErr(w, 400, errors.New("至少填一项期望结果：应出现的关键词、应命中的文档、应调用的工具、要带引用或应该拒答"))
		return
	}
	if q := strings.TrimSpace(req.Question); q != "" {
		fc.Question = q
	}
	if a := strings.TrimSpace(req.Agent); a != "" {
		fc.Agent = a
	}
	fc.Expect, fc.Status, fc.UpdatedBy, fc.UpdatedAt = e, "ready", actorName(c.P.User), time.Now()
	err := col.Put(r.Context(), fc.ID, fc)
	c.audit(s, r, "eval.feedback_save", fc.ID, truncateRunes(fc.Question, 60), err)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, fc)
}

func (s *Server) evalFeedbackDelete(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.feedbackCol(c.WS).Delete(r.Context(), r.PathValue("id"))
	c.audit(s, r, "eval.feedback_delete", r.PathValue("id"), "", err)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func cleanExpect(e eval.Expect) eval.Expect {
	clean := func(in []string) []string {
		var out []string
		for _, s := range in {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	e.Tool = strings.TrimSpace(e.Tool)
	e.Keywords, e.Sources, e.Evidence = clean(e.Keywords), clean(e.Sources), clean(e.Evidence)
	return e
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
