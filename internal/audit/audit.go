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
	slog.Info("audit", "action", e.Action, "actor", e.Actor, "workspace", e.Workspace, "target", e.Target, "result", e.Result)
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
	Limit     int
}

// List 返回最近的记录（新的在前）。
func (l *Log) List(ctx context.Context, q Query) ([]Entry, error) {
	if l == nil || l.st == nil {
		return nil, nil
	}
	if q.Workspace == "" {
		q.Workspace = store.Global
	}
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 200
	}
	scan := q.Limit
	if q.Action != "" || q.Actor != "" {
		scan = 5000 // 有筛选条件时多读一些再过滤
	}
	all, err := store.Load[Entry](ctx, store.Of(l.st, kind, q.Workspace), scan)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, q.Limit)
	for _, e := range all {
		if q.Action != "" && !strings.HasPrefix(e.Action, q.Action) {
			continue
		}
		if q.Actor != "" && e.ActorID != q.Actor {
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
