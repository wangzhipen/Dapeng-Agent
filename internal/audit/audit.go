// Package audit 记录谁在什么时候做了什么：登录、成员和权限变更、知识库修改、提示词发布、
// 工作流审批、写操作确认等。按工作空间分开存放，平台级操作记在全局。
package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Entry 是一条审计日志。
type Entry struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Workspace string    `json:"workspace"`
	ActorID   string    `json:"actorId"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	Result    string    `json:"result"` // ok | failed | denied
	IP        string    `json:"ip,omitempty"`
}

// Log 写审计日志。写入失败只记应用日志，不影响业务操作。
type Log struct {
	st store.Store
}

// New 创建审计日志；st 为 nil 时只输出到应用日志。
func New(st store.Store) *Log { return &Log{st: st} }

const kind = "audit"

// Write 写入一条记录。
func (l *Log) Write(ctx context.Context, e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	if e.Result == "" {
		e.Result = "ok"
	}
	if e.Workspace == "" {
		e.Workspace = store.Global
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	e.ID = e.Time.Format("20060102150405") + "_" + hex.EncodeToString(b)
	e.Detail = cut(e.Detail, 500)
	if e.Result != "" && e.Result != "ok" {
		// 失败的操作把说明（含失败原因）也打进日志，方便排查
		slog.Warn("audit", "action", e.Action, "actor", e.Actor, "workspace", e.Workspace, "target", e.Target, "result", e.Result, "detail", e.Detail)
	} else {
		slog.Info("audit", "action", e.Action, "actor", e.Actor, "workspace", e.Workspace, "target", e.Target, "result", e.Result)
	}
	if l == nil || l.st == nil {
		return
	}
	// 审计写入不受请求取消影响
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := l.st.Put(wctx, kind, e.Workspace, e.ID, e); err != nil {
		slog.Error("写审计日志失败", "err", err, "action", e.Action)
	}
}

// Query 是查询条件。
type Query struct {
	Workspace string
	Action    string // 前缀匹配，如 "member."
	Actor     string // 用户 ID
	Result    string // ok | failed | denied
	Keyword   string // 在操作人、动作、对象、说明、IP 里找，不区分大小写
	Since     time.Time
	Until     time.Time
	Limit     int // 最多 MaxLimit 条
}

// MaxLimit 是一次查询最多返回的条数（导出也受此限制）。
const MaxLimit = 5000

func (q Query) filtered() bool {
	return q.Action != "" || q.Actor != "" || q.Result != "" || q.Keyword != "" || !q.Since.IsZero() || !q.Until.IsZero()
}

func (q Query) match(e Entry) bool {
	if q.Action != "" && !strings.HasPrefix(e.Action, q.Action) {
		return false
	}
	if q.Actor != "" && e.ActorID != q.Actor {
		return false
	}
	if q.Result != "" && e.Result != q.Result {
		return false
	}
	if !q.Since.IsZero() && e.Time.Before(q.Since) {
		return false
	}
	if !q.Until.IsZero() && !e.Time.Before(q.Until) {
		return false
	}
	if q.Keyword != "" {
		k := strings.ToLower(q.Keyword)
		hay := strings.ToLower(strings.Join([]string{e.Actor, e.ActorID, e.Action, e.Target, e.Detail, e.IP}, "\n"))
		if !strings.Contains(hay, k) {
			return false
		}
	}
	return true
}

// List 返回最近的记录（新的在前）。
func (l *Log) List(ctx context.Context, q Query) ([]Entry, error) {
	if l == nil || l.st == nil {
		return nil, nil
	}
	if q.Workspace == "" {
		q.Workspace = store.Global
	}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	if q.Limit > MaxLimit {
		q.Limit = MaxLimit
	}
	col := store.Of(l.st, kind, q.Workspace)
	// 筛选条件交给数据库：按时间、动作前缀、操作人、结果、关键字过滤，不受条数限制，能查到很早的记录
	f := store.Find{Since: q.Since, Until: q.Until, TimeField: "time", Text: q.Keyword, Limit: q.Limit, Equal: map[string]string{}, Prefix: map[string]string{}}
	if q.Action != "" {
		f.Prefix["action"] = q.Action
	}
	if q.Actor != "" {
		f.Equal["actorId"] = q.Actor
	}
	if q.Result != "" {
		f.Equal["result"] = q.Result
	}
	if q.Keyword != "" {
		// 关键字在数据库里按整条记录粗筛，再在下面按指定字段精确过滤，多取一些
		f.Limit = min(q.Limit*4, 4*MaxLimit)
	}
	all, ok, err := store.FindIn[Entry](ctx, col, f)
	if !ok {
		scan := q.Limit
		if q.filtered() {
			scan = 20000 // 存储不支持条件查询时多读一些再过滤
		}
		all, err = store.Load[Entry](ctx, col, scan)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, q.Limit)
	for _, e := range all {
		if !q.match(e) {
			continue
		}
		out = append(out, e)
		if len(out) >= q.Limit {
			break
		}
	}
	return out, nil
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
