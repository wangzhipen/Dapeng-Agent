package server

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// 调优相关接口：检索调试、切分预览、检索配置、评测实验记录、提示词版本对比。

func (s *Server) history(c *call) eval.History {
	return eval.History{Col: store.Of(s.App.Store, "experiment", c.WS), Keep: 200}
}

// ---- 知识库检索调试 ----

type searchReq struct {
	Query         string   `json:"query"`
	TopK          int      `json:"topK"`
	Mode          string   `json:"mode"`
	Rerank        string   `json:"rerank"`
	Candidates    int      `json:"candidates"`
	MinScore      float64  `json:"minScore"`
	Rewrite       string   `json:"rewrite"`
	ContextWindow int      `json:"contextWindow"`
	Topics        []string `json:"topics"`
	MaxPerDoc     int      `json:"maxPerDoc"`
	History       []string `json:"history"`
}

func (q searchReq) options() rag.SearchOptions {
	return rag.SearchOptions{
		TopK:          min(q.TopK, 20),
		Mode:          q.Mode,
		Rerank:        q.Rerank,
		Candidates:    min(q.Candidates, 50),
		MinScore:      q.MinScore,
		Rewrite:       q.Rewrite,
		ContextWindow: min(q.ContextWindow, 2),
		Topics:        q.Topics,
		MaxPerDoc:     q.MaxPerDoc,
		History:       q.History,
	}
}

func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request, c *call) {
	var req searchReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	start := time.Now()
	hits, err := c.RT.KB.Search(r.Context(), req.Query, req.options())
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "durationMs": time.Since(start).Milliseconds()})
}

// kbDebug 返回检索的完整过程：分词、两路召回、融合、过滤、重排、最终结果。
func (s *Server) kbDebug(w http.ResponseWriter, r *http.Request, c *call) {
	var req searchReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	hits, tr, err := c.RT.KB.SearchDebug(r.Context(), req.Query, req.options())
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "trace": tr})
}

// kbChunkPreview 用指定切分配置切一段文本，不写入知识库。
func (s *Server) kbChunkPreview(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Text  string           `json:"text"`
		DocID string           `json:"docId"`
		Chunk rag.ChunkOptions `json:"chunk"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	text := req.Text
	if req.DocID != "" {
		srcs, err := c.RT.KB.Sources(r.Context())
		if err != nil {
			writeErr(w, 500, err)
			return
		}
		doc, ok := c.RT.KB.Doc(req.DocID)
		if !ok || !c.RT.KB.CanSee(r.Context(), req.DocID) {
			writeErr(w, 404, rag.ErrDocNotFound)
			return
		}
		text = ""
		for _, s := range srcs {
			if s.Source == doc.Source {
				text = s.Text
			}
		}
		if text == "" {
			writeErr(w, 400, errors.New("这篇文档没有保存原文，请重新导入后再预览"))
			return
		}
	}
	if strings.TrimSpace(text) == "" {
		writeErr(w, 400, errors.New("请粘贴要切分的文本，或选择一篇文档"))
		return
	}
	if textutil.RuneLen(text) > 200000 {
		writeErr(w, 400, errors.New("文本太长，预览最多 20 万字"))
		return
	}
	opt, err := req.Chunk.Normalize()
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	pieces := opt.Chunk(text)
	type piece struct {
		Heading string `json:"heading,omitempty"`
		Text    string `json:"text"`
		Runes   int    `json:"runes"`
	}
	out := make([]piece, len(pieces))
	total, longest, shortest := 0, 0, 0
	for i, p := range pieces {
		n := textutil.RuneLen(p.Text)
		out[i] = piece{Heading: p.Heading, Text: p.Text, Runes: n}
		total += n
		longest = max(longest, n)
		if i == 0 || n < shortest {
			shortest = n
		}
	}
	avg := 0
	if len(pieces) > 0 {
		avg = total / len(pieces)
	}
	writeJSON(w, 200, map[string]any{"chunk": opt, "pieces": out, "count": len(out), "avgRunes": avg, "maxRunes": longest, "minRunes": shortest, "sourceRunes": textutil.RuneLen(text)})
}

func (s *Server) kbDocChunks(w http.ResponseWriter, r *http.Request, c *call) {
	if !c.RT.KB.CanSee(r.Context(), r.PathValue("id")) {
		writeErr(w, 404, rag.ErrDocNotFound)
		return
	}
	chunks, err := c.RT.KB.DocChunks(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, chunks)
}

type kbConfigView struct {
	rag.Config
	Strategies   []string `json:"strategies"`
	RerankModes  []string `json:"rerankModes"`
	RewriteModes []string `json:"rewriteModes"`
	// APIRerank 表示是否配置了重排模型（api 重排可用）。
	APIRerank   string `json:"apiRerank,omitempty"`
	ChatModel   string `json:"chatModel"`
	Embedder    string `json:"embedder"`
	Store       string `json:"store"`
	DocsMissing int    `json:"docsWithoutSource"`
}

func (s *Server) kbConfigBody(r *http.Request, c *call) kbConfigView {
	v := kbConfigView{Config: c.RT.KB.Config(), Strategies: rag.Strategies, RerankModes: rag.RerankModes, RewriteModes: rag.RewriteModes, ChatModel: c.RT.Model.Name()}
	if m := s.App.ActiveModel(); m.RerankModel != "" {
		v.APIRerank = m.RerankModel
	}
	info := c.RT.KB.Info()
	v.Embedder, _ = info["embedder"].(string)
	v.Store, _ = info["store"].(string)
	v.DocsMissing, _ = c.RT.KB.DocsWithoutSource(r.Context())
	return v
}

func (s *Server) kbConfig(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, s.kbConfigBody(r, c))
}

func (s *Server) kbSetConfig(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		rag.Config
		Reindex bool `json:"reindex"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	changed, err := c.RT.KB.SetConfig(r.Context(), req.Config, actorName(c.P.User))
	cfg := c.RT.KB.Config()
	c.audit(s, r, "kb.config", c.WS, fmt.Sprintf("切分 %s，检索 %s，重排 %s，Top%d", cfg.Chunk, cfg.Mode, cfg.Rerank, cfg.TopK), err)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	body := map[string]any{"config": s.kbConfigBody(r, c), "chunkChanged": changed}
	if changed && req.Reindex {
		res, err := c.RT.KB.Reindex(r.Context())
		c.audit(s, r, "kb.reindex", c.WS, fmt.Sprintf("重建 %d 篇，%d 块", len(res.Rebuilt), res.Chunks), err)
		if err != nil {
			writeErr(w, 500, err)
			return
		}
		body["reindex"] = res
	}
	writeJSON(w, 200, body)
}

func (s *Server) kbReindex(w http.ResponseWriter, r *http.Request, c *call) {
	res, err := c.RT.KB.Reindex(r.Context())
	c.audit(s, r, "kb.reindex", c.WS, fmt.Sprintf("重建 %d 篇，%d 块", len(res.Rebuilt), res.Chunks), err)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, res)
}

// ---- 评测与实验记录 ----

func (s *Server) evalSets(w http.ResponseWriter, r *http.Request, c *call) {
	files, _ := filepath.Glob(s.App.Path("evals", "*.yaml"))
	type set struct {
		Name      string `json:"name"`
		Cases     int    `json:"cases"`
		Retrieval int    `json:"retrievalCases"`
	}
	out := []set{}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".yaml")
		cases, err := eval.LoadCases(f)
		if err != nil {
			continue
		}
		out = append(out, set{Name: name, Cases: len(cases), Retrieval: len(eval.RetrievalCases(cases))})
	}
	// 线上差评转成的评测集
	if cases, err := s.feedbackEvalCases(r.Context(), c.WS); err == nil && len(cases) > 0 {
		out = append(out, set{Name: FeedbackSet, Cases: len(cases), Retrieval: len(eval.RetrievalCases(cases))})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name == "default" || out[i].Name < out[j].Name && out[j].Name != "default"
	})
	writeJSON(w, 200, out)
}

func (s *Server) lockEval(w http.ResponseWriter) bool {
	if !s.evalMu.TryLock() {
		writeErr(w, 409, errors.New("已有评测在运行，请稍后"))
		return false
	}
	return true
}

func (s *Server) saveExperiment(r *http.Request, c *call, e *eval.Experiment) {
	e.Finish()
	e.Embedder = s.App.CurrentEmbedder().Name()
	if err := s.history(c).Save(r.Context(), *e); err != nil {
		e.ID = ""
	}
	c.audit(s, r, "eval."+e.Kind, e.ID, strings.Join(e.Labels, " / "), nil)
}

func (s *Server) evalRun(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Set      string   `json:"set"`
		Prompt   string   `json:"prompt"`
		Versions []string `json:"versions"`
		Note     string   `json:"note"`
		Judge    bool     `json:"judge"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	cases, err := s.loadCases(r.Context(), c.WS, req.Set)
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
	if !s.lockEval(w) {
		return
	}
	defer s.evalMu.Unlock()
	e := eval.NewExperiment(eval.KindPrompt, setName(req.Set), actorName(c.P.User), c.RT.Model.Name(), trimNote(req.Note))
	e.Prompt = "assistant"
	for _, v := range req.Versions {
		e.Prompts = append(e.Prompts, eval.RunWith(r.Context(), c.RT.Agent, cases, v, eval.Options{Judge: req.Judge}))
	}
	s.saveExperiment(r, c, &e)
	writeJSON(w, 200, map[string]any{"id": e.ID, "summaries": e.Prompts, "markdown": e.Markdown, "best": e.Best})
}

func (s *Server) evalRetrieval(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Set     string                 `json:"set"`
		K       int                    `json:"k"`
		Configs []eval.RetrievalConfig `json:"configs"`
		Note    string                 `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	cases, err := s.loadCases(r.Context(), c.WS, req.Set)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.K <= 0 || req.K > 20 {
		req.K = 3
	}
	if len(req.Configs) > 8 {
		writeErr(w, 400, errors.New("一次最多对比 8 种检索方式"))
		return
	}
	if !s.lockEval(w) {
		return
	}
	defer s.evalMu.Unlock()
	res, err := eval.Retrieval(r.Context(), c.RT.KB, cases, req.K, req.Configs)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	e := eval.NewExperiment(eval.KindRetrieval, setName(req.Set), actorName(c.P.User), c.RT.Model.Name(), trimNote(req.Note))
	e.Retrieval = res
	s.saveExperiment(r, c, &e)
	writeJSON(w, 200, map[string]any{"id": e.ID, "results": res, "best": e.Best})
}

func (s *Server) evalChunking(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Set    string             `json:"set"`
		K      int                `json:"k"`
		Mode   string             `json:"mode"`
		Rerank string             `json:"rerank"`
		Chunks []rag.ChunkOptions `json:"chunks"`
		Note   string             `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	cases, err := s.loadCases(r.Context(), c.WS, req.Set)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.K <= 0 || req.K > 20 {
		req.K = 3
	}
	if !s.lockEval(w) {
		return
	}
	defer s.evalMu.Unlock()
	res, err := eval.Chunking(r.Context(), c.RT.KB, cases, req.K, eval.RetrievalConfig{Mode: req.Mode, Rerank: req.Rerank}, req.Chunks)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	e := eval.NewExperiment(eval.KindChunking, setName(req.Set), actorName(c.P.User), c.RT.Model.Name(), trimNote(req.Note))
	e.Chunking = res
	s.saveExperiment(r, c, &e)
	writeJSON(w, 200, map[string]any{"id": e.ID, "results": res, "best": e.Best})
}

func (s *Server) experiments(w http.ResponseWriter, r *http.Request, c *call) {
	list, err := s.history(c).List(r.Context(), 100)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if kind := r.URL.Query().Get("kind"); kind != "" {
		var keep []eval.Experiment
		for _, e := range list {
			if e.Kind == kind {
				keep = append(keep, e)
			}
		}
		list = keep
	}
	if list == nil {
		list = []eval.Experiment{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) experimentGet(w http.ResponseWriter, r *http.Request, c *call) {
	e, err := s.history(c).Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, errors.New("实验记录不存在"))
		return
	}
	writeJSON(w, 200, e)
}

func (s *Server) experimentDelete(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.history(c).Delete(r.Context(), r.PathValue("id"))
	c.audit(s, r, "eval.delete", r.PathValue("id"), "", err)
	if err != nil {
		writeErr(w, 404, errors.New("实验记录不存在"))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func setName(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

func trimNote(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

// ---- 提示词版本对比 ----

func (s *Server) promptDiff(w http.ResponseWriter, r *http.Request, c *call) {
	q := r.URL.Query()
	d, err := c.RT.Prompts.Diff(r.PathValue("id"), q.Get("from"), q.Get("to"))
	if err != nil {
		if errors.Is(err, prompt.ErrNotFound) {
			writeErr(w, 404, err)
		} else {
			writeErr(w, 400, err)
		}
		return
	}
	writeJSON(w, 200, d)
}
