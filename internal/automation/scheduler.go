// Package automation 让工作流自动运行：定时触发（@every 30m、@daily 09:00、@weekdays 18:00），
// 以及通过 Webhook 由业务系统事件触发（见 server 的 /api/hooks/{workflow}）。
package automation

import (
	"context"
	"fmt"
	"log/slog"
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
	Workflow string    `json:"workflow"`
	Spec     string    `json:"schedule"`
	NextRun  time.Time `json:"nextRun"`
	LastRun  string    `json:"lastRun,omitempty"`
	LastErr  string    `json:"lastError,omitempty"`
	sched    Schedule
	inputs   map[string]string
}

// Scheduler 按时触发工作流。
type Scheduler struct {
	engine *workflow.Engine
	loc    *time.Location
	mu     sync.Mutex
	jobs   []*Job
	now    func() time.Time
}

// New 从工作流定义里的 schedule 字段建立定时任务。
func New(engine *workflow.Engine, loc *time.Location) (*Scheduler, error) {
	if loc == nil {
		loc = time.Local
	}
	s := &Scheduler{engine: engine, loc: loc, now: time.Now}
	for _, d := range engine.List() {
		if d.Schedule == "" {
			continue
		}
		sched, err := Parse(d.Schedule)
		if err != nil {
			return nil, fmt.Errorf("工作流 %s: %w", d.ID, err)
		}
		s.jobs = append(s.jobs, &Job{Workflow: d.ID, Spec: d.Schedule, sched: sched, inputs: d.ScheduleInputs, NextRun: sched.Next(s.now().In(loc))})
	}
	return s, nil
}

// Jobs 返回定时任务状态。
func (s *Scheduler) Jobs() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, len(s.jobs))
	for i, j := range s.jobs {
		out[i] = *j
	}
	return out
}

// Start 每 30 秒检查一次到期任务，直到 ctx 结束。
func (s *Scheduler) Start(ctx context.Context) {
	if len(s.jobs) == 0 {
		return
	}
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
	now := s.now().In(s.loc)
	s.mu.Lock()
	var due []*Job
	for _, j := range s.jobs {
		if !now.Before(j.NextRun) {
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
		run, err := s.engine.Start(ctx, j.Workflow, inputs, "schedule")
		s.mu.Lock()
		j.LastRun, j.LastErr = run.ID, ""
		if err != nil {
			j.LastErr = err.Error()
		}
		s.mu.Unlock()
		slog.Info("定时工作流已运行", "workflow", j.Workflow, "run", run.ID, "status", run.Status, "err", err)
	}
}
