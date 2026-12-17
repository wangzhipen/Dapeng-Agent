// Package trace 记录每次智能体运行的完整轨迹（每一步模型调用、工具调用、耗时、token），
// 并汇总成指标，用来定位问题、持续调优效果。
package trace

import (
	"context"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Step 是运行中的一步。
type Step struct {
	Type       string `json:"type"` // llm | tool | retrieve | approval
	Name       string `json:"name"`
	Input      string `json:"input,omitempty"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	Tokens     int    `json:"tokens,omitempty"`
	DurationMS int64  `json:"durationMs"`
	Risk       string `json:"risk,omitempty"`
	Approved   *bool  `json:"approved,omitempty"`
}

// Record 是一次运行的记录。
type Record struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"` // chat | workflow | eval
	Agent         string    `json:"agent"`
	PromptVersion string    `json:"promptVersion,omitempty"`
	Model         string    `json:"model"`
	Question      string    `json:"question"`
	Answer        string    `json:"answer"`
	Status        string    `json:"status"` // done | error | waiting_confirm | rejected
	Error         string    `json:"error,omitempty"`
	Steps         []Step    `json:"steps"`
	Tokens        int       `json:"tokens"`
	DurationMS    int64     `json:"durationMs"`
	Citations     int       `json:"citations"`
	Feedback      int       `json:"feedback"` // 1 有用，-1 没用，0 未评价
	FeedbackNote  string    `json:"feedbackNote,omitempty"`
	StartedAt     time.Time `json:"startedAt"`
}

// Store 在内存中保存最近的运行记录，并写入持久化层（PostgreSQL 或本地文件）。
type Store struct {
	mu      sync.RWMutex
	col     *store.Collection
	limit   int
	records []Record
	index   map[string]int
}

// NewStore 创建存储，启动时加载最近的 limit 条记录；col 为 nil 时只保存在内存里。
func NewStore(col *store.Collection, limit int) (*Store, error) {
	if limit <= 0 {
		limit = 2000
	}
	s := &Store{col: col, limit: limit, index: map[string]int{}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	recs, err := store.Load[Record](ctx, col, limit)
	if err != nil {
		return nil, err
	}
	for i := len(recs) - 1; i >= 0; i-- { // 存储里是新的在前，内存里按时间正序
		s.appendLocked(recs[i])
	}
	return s, nil
}

func (s *Store) appendLocked(r Record) {
	if i, ok := s.index[r.ID]; ok {
		s.records[i] = r
		return
	}
	s.records = append(s.records, r)
	if len(s.records) > s.limit {
		s.records = s.records[len(s.records)-s.limit:]
	}
	s.index = make(map[string]int, len(s.records))
	for i, rec := range s.records {
		s.index[rec.ID] = i
	}
}

// Save 保存（或更新）一条记录。
func (s *Store) Save(r Record) error {
	s.mu.Lock()
	prev := ""
	if i, ok := s.index[r.ID]; ok {
		prev = s.records[i].Status
	}
	s.appendLocked(r)
	s.mu.Unlock()
	if finished(r.Status) && !finished(prev) {
		if f := observer.Load(); f != nil {
			(*f)(r)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.col.Put(ctx, r.ID, r)
}

// Get 返回一条记录。
func (s *Store) Get(id string) (Record, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i, ok := s.index[id]; ok {
		return s.records[i], true
	}
	return Record{}, false
}

// Feedback 记录用户对回答的评价（👍/👎），这是线上调优最直接的信号。
func (s *Store) Feedback(id string, score int, note string) error {
	r, ok := s.Get(id)
	if !ok {
		return os.ErrNotExist
	}
	if score > 0 {
		score = 1
	} else if score < 0 {
		score = -1
	}
	r.Feedback, r.FeedbackNote = score, note
	return s.Save(r)
}

// Recent 返回最近的记录（新的在前）。
func (s *Store) Recent(n int, kind string) []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Record
	for i := len(s.records) - 1; i >= 0 && (n <= 0 || len(out) < n); i-- {
		if kind == "" || s.records[i].Kind == kind {
			out = append(out, s.records[i])
		}
	}
	return out
}

// Filter 是运行记录的筛选条件，空字段表示不限。
type Filter struct {
	Kind     string    // chat | workflow | eval
	Status   string    // "done" 成功（含工作流 succeeded），"failed" 出错，"declined" 用户拒绝或停止，其他按原样匹配
	Keyword  string    // 在问题、回答、错误、智能体、工具名里找，不区分大小写
	Since    time.Time // 只要这个时间以后开始的
	Feedback int       // 1 只要有用，-1 只要没用
	Limit    int
}

// Search 按条件返回最近的记录（新的在前）。
func (s *Store) Search(f Filter) []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	kw := strings.ToLower(strings.TrimSpace(f.Keyword))
	var out []Record
	for i := len(s.records) - 1; i >= 0 && (f.Limit <= 0 || len(out) < f.Limit); i-- {
		r := s.records[i]
		if !f.Since.IsZero() && r.StartedAt.Before(f.Since) {
			continue
		}
		if f.Kind != "" && r.Kind != f.Kind {
			continue
		}
		if f.Status != "" {
			switch f.Status {
			case "failed":
				if r.Status != "error" && r.Status != "failed" {
					continue
				}
			case "done":
				if !succeeded(r.Status) {
					continue
				}
			case "declined":
				if !declined(r.Status) {
					continue
				}
			default:
				if r.Status != f.Status {
					continue
				}
			}
		}
		if f.Feedback != 0 && r.Feedback != f.Feedback {
			continue
		}
		if kw != "" && !recordHas(r, kw) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func recordHas(r Record, kw string) bool {
	parts := []string{r.Question, r.Answer, r.Error, r.Agent, r.ID, r.PromptVersion}
	for _, st := range r.Steps {
		parts = append(parts, st.Name)
	}
	return strings.Contains(strings.ToLower(strings.Join(parts, "\n")), kw)
}

// ToolStat 是单个工具的统计。
type ToolStat struct {
	Name   string  `json:"name"`
	Calls  int     `json:"calls"`
	Errors int     `json:"errors"`
	AvgMS  float64 `json:"avgMs"`
}

// Metrics 是汇总指标。
type Metrics struct {
	Runs         int            `json:"runs"`
	SuccessRate  float64        `json:"successRate"` // 已结束的运行里成功的比例；进行中、等确认、用户拒绝或停止的不计入
	Finished     int            `json:"finished"`    // 计入成功率的运行数
	Pending      int            `json:"pending"`     // 进行中或等用户确认
	Declined     int            `json:"declined"`    // 用户拒绝执行或中途停止
	AvgLatencyMS float64        `json:"avgLatencyMs"`
	P95LatencyMS int64          `json:"p95LatencyMs"`
	AvgTokens    float64        `json:"avgTokens"`
	TotalTokens  int            `json:"totalTokens"`
	WithCitation float64        `json:"withCitationRate"`
	Feedback     int            `json:"feedbackCount"`
	Positive     float64        `json:"positiveRate"`
	Tools        []ToolStat     `json:"tools"`
	ByAgent      map[string]int `json:"byAgent"`
}

// Summary 汇总 since 之后的对话类运行。
func (s *Store) Summary(since time.Time) Metrics {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := Metrics{ByAgent: map[string]int{}}
	var lat []int64
	ok, cited, pos := 0, 0, 0
	tools := map[string]*ToolStat{}
	toolMS := map[string]int64{}
	for _, r := range s.records {
		if r.StartedAt.Before(since) || r.Kind == "eval" {
			continue
		}
		m.Runs++
		m.ByAgent[r.Agent]++
		switch {
		case !finished(r.Status):
			m.Pending++
		case declined(r.Status):
			m.Declined++
		default:
			m.Finished++
			if succeeded(r.Status) {
				ok++
			}
		}
		if r.Citations > 0 {
			cited++
		}
		if r.Feedback != 0 {
			m.Feedback++
			if r.Feedback > 0 {
				pos++
			}
		}
		m.TotalTokens += r.Tokens
		lat = append(lat, r.DurationMS)
		for _, st := range r.Steps {
			if st.Type != "tool" {
				continue
			}
			t := tools[st.Name]
			if t == nil {
				t = &ToolStat{Name: st.Name}
				tools[st.Name] = t
			}
			t.Calls++
			if st.Error != "" {
				t.Errors++
			}
			toolMS[st.Name] += st.DurationMS
		}
	}
	if m.Runs > 0 {
		if m.Finished > 0 {
			m.SuccessRate = float64(ok) / float64(m.Finished)
		}
		m.WithCitation = float64(cited) / float64(m.Runs)
		m.AvgTokens = float64(m.TotalTokens) / float64(m.Runs)
		var sum int64
		for _, l := range lat {
			sum += l
		}
		m.AvgLatencyMS = float64(sum) / float64(len(lat))
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		m.P95LatencyMS = lat[min(len(lat)-1, len(lat)*95/100)]
	}
	if m.Feedback > 0 {
		m.Positive = float64(pos) / float64(m.Feedback)
	}
	for name, t := range tools {
		t.AvgMS = float64(toolMS[name]) / float64(t.Calls)
		m.Tools = append(m.Tools, *t)
	}
	sort.Slice(m.Tools, func(i, j int) bool { return m.Tools[i].Calls > m.Tools[j].Calls })
	return m
}

// Prune 从内存里去掉 before 之前开始的记录（持久化层由数据保留任务统一清理），返回去掉的条数。
func (s *Store) Prune(before time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.records[:0]
	for _, r := range s.records {
		if !r.StartedAt.Before(before) {
			kept = append(kept, r)
		}
	}
	n := len(s.records) - len(kept)
	if n == 0 {
		return 0
	}
	clear(s.records[len(kept):])
	s.records = kept
	s.index = make(map[string]int, len(s.records))
	for i, rec := range s.records {
		s.index[rec.ID] = i
	}
	return n
}

var observer atomic.Pointer[func(Record)]

// SetObserver 设置运行结束时的回调（监控指标用）。每条记录只在第一次进入结束状态时回调一次。
func SetObserver(f func(Record)) {
	if f == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&f)
}

// succeeded：对话完成（done）或工作流成功（succeeded）。
func succeeded(status string) bool { return status == "done" || status == "succeeded" }

// declined：用户拒绝执行写操作、审批驳回或中途停止，不算智能体失败。
func declined(status string) bool { return status == "rejected" || status == "cancelled" }

func finished(status string) bool {
	switch status {
	case "", "running", "waiting", "waiting_confirm", "waiting_approval":
		return false
	}
	return true
}
