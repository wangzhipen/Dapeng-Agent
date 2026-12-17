// Package trace 记录每次智能体运行的完整轨迹（每一步模型调用、工具调用、耗时、token），
// 并汇总成指标，用来定位问题、持续调优效果。
package trace

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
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

// Store 在内存中保存最近的运行记录，并追加写入 JSONL 文件。
type Store struct {
	mu      sync.RWMutex
	path    string
	limit   int
	records []Record
	index   map[string]int
}

// NewStore 创建存储，启动时加载文件里最近的记录。
func NewStore(path string, limit int) (*Store, error) {
	if limit <= 0 {
		limit = 2000
	}
	s := &Store{path: path, limit: limit, index: map[string]int{}}
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	latest := map[string]Record{}
	var order []string
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.ID != "" {
			if _, seen := latest[r.ID]; !seen {
				order = append(order, r.ID)
			}
			latest[r.ID] = r // 同一 ID 以最后一条为准（例如追加了反馈）
		}
	}
	for _, id := range order {
		s.appendLocked(latest[id])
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
	s.appendLocked(r)
	s.mu.Unlock()
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(r)
	_, err = f.Write(append(b, '\n'))
	return err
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
	SuccessRate  float64        `json:"successRate"`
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
		if r.Status == "done" {
			ok++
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
		m.SuccessRate = float64(ok) / float64(m.Runs)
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
