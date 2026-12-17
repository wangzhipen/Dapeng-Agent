// Package automation 让工作流自动运行：定时触发（@every 30m、@daily 09:00、@weekdays 18:00），
// 以及通过 Webhook 由业务系统事件触发（见 server 的 /api/hooks/{workflow}）。
package automation

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/workflow"
)

// Schedule 是解析后的定时规则。
type Schedule struct {
	Every    time.Duration
	Hour     int
	Minute   int
	Weekdays bool // 仅工作日
	Daily    bool
}

// Parse 解析定时规则。
func Parse(spec string) (Schedule, error) {
	f := strings.Fields(strings.TrimSpace(spec))
	if len(f) != 2 {
		return Schedule{}, fmt.Errorf("定时规则 %q 应为 \"@every 30m\"、\"@daily 09:00\" 或 \"@weekdays 18:00\"", spec)
	}
	switch f[0] {
	case "@every":
		d, err := time.ParseDuration(f[1])
		if err != nil || d < time.Minute {
			return Schedule{}, fmt.Errorf("间隔 %q 不合法（至少 1m）", f[1])
		}
		return Schedule{Every: d}, nil
	case "@daily", "@weekdays":
		hm := strings.Split(f[1], ":")
		if len(hm) != 2 {
			return Schedule{}, fmt.Errorf("时间 %q 应为 HH:MM", f[1])
		}
		h, err1 := strconv.Atoi(hm[0])
		m, err2 := strconv.Atoi(hm[1])
		if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return Schedule{}, fmt.Errorf("时间 %q 不合法", f[1])
		}
		return Schedule{Hour: h, Minute: m, Daily: true, Weekdays: f[0] == "@weekdays"}, nil
	}
	return Schedule{}, fmt.Errorf("不支持的定时规则 %q", spec)
}

// Next 返回 after 之后的下一次触发时间。
func (s Schedule) Next(after time.Time) time.Time {
	if s.Every > 0 {
		return after.Truncate(s.Every).Add(s.Every)
	}
	t := time.Date(after.Year(), after.Month(), after.Day(), s.Hour, s.Minute, 0, 0, after.Location())
	for !t.After(after) || (s.Weekdays && (t.Weekday() == time.Saturday || t.Weekday() == time.Sunday)) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// Job 是一个定时任务。
type Job struct {
	Workspace string     `json:"workspace,omitempty"`
	Workflow  string     `json:"workflow"`
	Name      string     `json:"name,omitempty"`
	Spec      string     `json:"schedule"`
	NextRun   time.Time  `json:"nextRun"`
	LastRun   string     `json:"lastRun,omitempty"`
	LastAt    *time.Time `json:"lastAt,omitempty"`
	LastErr   string     `json:"lastError,omitempty"`
	Error     string     `json:"error,omitempty"` // 定时规则写错时的原因
	sched     Schedule
	inputs    map[string]string
	engine    *workflow.Engine
}

// Scheduler 按时触发各工作空间的工作流。流程的定时规则改了以后，下一次检查时自动生效。
type Scheduler struct {
	loc     *time.Location
	mu      sync.Mutex
	engines map[string]*workflow.Engine // 工作空间 → 引擎
	jobs    map[string]*Job             // 工作空间/流程 → 任务
	now     func() time.Time
}

// NewScheduler 创建空的调度器，用 Register 加入各工作空间的引擎。
func NewScheduler(loc *time.Location) *Scheduler {
	if loc == nil {
		loc = time.Local
	}
	return &Scheduler{loc: loc, engines: map[string]*workflow.Engine{}, jobs: map[string]*Job{}, now: time.Now}
}

// New 用一个引擎建立调度器（单空间，命令行和测试用）。定时规则写错时返回错误。
func New(engine *workflow.Engine, loc *time.Location) (*Scheduler, error) {
	s := NewScheduler(loc)
	for _, d := range engine.List() {
		if d.Schedule == "" {
			continue
		}
		if _, err := Parse(d.Schedule); err != nil {
			return nil, fmt.Errorf("工作流 %s: %w", d.ID, err)
		}
	}
	s.Register("", engine)
	return s, nil
}

// Register 加入（或替换）一个工作空间的引擎。
func (s *Scheduler) Register(ws string, engine *workflow.Engine) {
	s.mu.Lock()
	s.engines[ws] = engine
	s.mu.Unlock()
	s.Sync()
}

// Unregister 移除一个工作空间（空间被删除时）。
func (s *Scheduler) Unregister(ws string) {
	s.mu.Lock()
	delete(s.engines, ws)
	s.mu.Unlock()
	s.Sync()
}

// Sync 按各引擎当前的流程定义重建任务表：新加的定时开始计时，删掉或关闭的移除，规则改了的重新计算下次时间。
func (s *Scheduler) Sync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().In(s.loc)
	seen := map[string]bool{}
	for ws, eng := range s.engines {
		for _, d := range eng.List() {
			if strings.TrimSpace(d.Schedule) == "" {
				continue
			}
			key := ws + "/" + d.ID
			seen[key] = true
			j, ok := s.jobs[key]
			if ok && j.Spec == d.Schedule && j.engine == eng {
				j.Name, j.inputs = d.Name, d.ScheduleInputs
				continue
			}
			nj := &Job{Workspace: ws, Workflow: d.ID, Name: d.Name, Spec: d.Schedule, inputs: d.ScheduleInputs, engine: eng}
			if ok {
				nj.LastRun, nj.LastAt, nj.LastErr = j.LastRun, j.LastAt, j.LastErr
			}
			sched, err := Parse(d.Schedule)
			if err != nil {
				nj.Error = err.Error()
			} else {
				nj.sched = sched
				nj.NextRun = sched.Next(now)
			}
			s.jobs[key] = nj
		}
	}
	for k := range s.jobs {
		if !seen[k] {
			delete(s.jobs, k)
		}
	}
}

// Jobs 返回全部定时任务状态（按工作空间、流程排序）。
func (s *Scheduler) Jobs() []Job { return s.JobsOf("*") }

// JobsOf 返回某个工作空间的定时任务；ws 为 "*" 时返回全部。
func (s *Scheduler) JobsOf(ws string) []Job {
	s.Sync()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Job{}
	for _, j := range s.jobs {
		if ws == "*" || j.Workspace == ws {
			out = append(out, *j)
		}
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].Workspace != out[k].Workspace {
			return out[i].Workspace < out[k].Workspace
		}
		return out[i].Workflow < out[k].Workflow
	})
	return out
}

// Start 每 30 秒检查一次到期任务，直到 ctx 结束。
func (s *Scheduler) Start(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.Tick(ctx)
			}
		}
	}()
}

// Tick 运行所有到期任务（导出便于测试）。
func (s *Scheduler) Tick(ctx context.Context) {
	s.Sync()
	now := s.now().In(s.loc)
	s.mu.Lock()
	var due []*Job
	for _, j := range s.jobs {
		if j.Error == "" && !now.Before(j.NextRun) {
			due = append(due, j)
			j.NextRun = j.sched.Next(now)
		}
	}
	s.mu.Unlock()
	for _, j := range due {
		inputs := map[string]string{}
		for k, v := range j.inputs {
			inputs[k] = v
		}
		run, err := j.engine.Start(ctx, j.Workflow, inputs, "schedule")
		at := s.now().UTC()
		s.mu.Lock()
		j.LastRun, j.LastAt, j.LastErr = run.ID, &at, ""
		if err != nil {
			j.LastErr = err.Error()
		}
		s.mu.Unlock()
		slog.Info("定时工作流已运行", "workspace", j.Workspace, "workflow", j.Workflow, "run", run.ID, "status", run.Status, "err", err)
	}
}
