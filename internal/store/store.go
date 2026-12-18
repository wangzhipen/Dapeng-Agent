// Package store 是应用数据（账号、工作空间、运行记录、审计日志、提示词版本等）的持久化层。
//
// 数据按 (kind, workspace, id) 存放，值是 JSON。生产环境用 PostgreSQL（一张 app_records 表，
// data 字段为 jsonb），演示模式用本地 JSON 文件。各业务模块在内存里维护自己的索引和缓存，
// 这里只负责可靠落盘和按时间倒序读取。
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Global 是不属于任何工作空间的数据（用户、工作空间本身、登录会话等）使用的空间名。
const Global = "_global"

// ErrNotFound 表示记录不存在。
var ErrNotFound = errors.New("记录不存在")

// Doc 是一条原始记录。
type Doc struct {
	ID        string
	Data      json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Store 是持久化接口。
type Store interface {
	// Put 新增或覆盖一条记录；覆盖时保留最初的创建时间。
	Put(ctx context.Context, kind, ws, id string, v any) error
	// Get 读取一条记录到 v；不存在时返回 ErrNotFound。
	Get(ctx context.Context, kind, ws, id string, v any) error
	// List 按创建时间倒序返回记录，limit<=0 表示不限。
	List(ctx context.Context, kind, ws string, limit int) ([]Doc, error)
	Delete(ctx context.Context, kind, ws, id string) error
	// DeleteWorkspace 删除某个工作空间下的全部数据。
	DeleteWorkspace(ctx context.Context, ws string) error
	Name() string
	Close() error
}

// Collection 把 kind 和 workspace 固定下来，方便业务模块使用。nil 表示不持久化。
type Collection struct {
	S    Store
	Kind string
	WS   string
}

// Of 返回一个集合视图。
func Of(s Store, kind, ws string) *Collection {
	if s == nil {
		return nil
	}
	return &Collection{S: s, Kind: kind, WS: ws}
}

func (c *Collection) Put(ctx context.Context, id string, v any) error {
	if c == nil {
		return nil
	}
	return c.S.Put(ctx, c.Kind, c.WS, id, v)
}

func (c *Collection) Get(ctx context.Context, id string, v any) error {
	if c == nil {
		return ErrNotFound
	}
	return c.S.Get(ctx, c.Kind, c.WS, id, v)
}

func (c *Collection) Delete(ctx context.Context, id string) error {
	if c == nil {
		return nil
	}
	return c.S.Delete(ctx, c.Kind, c.WS, id)
}

// Load 读取最近的 limit 条记录（按创建时间倒序），逐条解析成 T。解析失败的记录会被跳过。
func Load[T any](ctx context.Context, c *Collection, limit int) ([]T, error) {
	if c == nil {
		return nil, nil
	}
	docs, err := c.S.List(ctx, c.Kind, c.WS, limit)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(docs))
	for _, d := range docs {
		var v T
		if json.Unmarshal(d.Data, &v) == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

// Pruner 是支持按时间批量清理的存储（PostgreSQL 和本地文件都支持），数据保留策略用。
type Pruner interface {
	DeleteBefore(ctx context.Context, kind string, before time.Time) (int64, error)
}

// Find 是按条件查历史记录的条件，空字段表示不限。用于运行记录、审计日志这类越积越多、
// 内存里只放最近一部分的数据：查更早的时间段时直接让数据库过滤，不受内存条数限制。
type Find struct {
	Since, Until time.Time         // 按创建时间过滤，Until 不含
	TimeField    string            // 不为空时 Since/Until 改按记录里的这个时间字段（RFC 3339）过滤
	Equal        map[string]string // JSON 顶层字段等于（按文本比较，数字写成 "-1"）
	Prefix       map[string]string // JSON 顶层字段以此开头
	Text         string            // 整条记录的 JSON 里包含这段文字（不区分大小写）
	Limit        int               // <=0 表示不限
}

// Finder 是支持条件查询的存储（PostgreSQL 和本地文件都支持）。
type Finder interface {
	Find(ctx context.Context, kind, ws string, f Find) ([]Doc, error)
}

// FindIn 按条件查询，解析成 T（新的在前）。存储不支持条件查询时返回 ok=false。
func FindIn[T any](ctx context.Context, c *Collection, f Find) (out []T, ok bool, err error) {
	if c == nil {
		return nil, false, nil
	}
	fd, ok := c.S.(Finder)
	if !ok {
		return nil, false, nil
	}
	docs, err := fd.Find(ctx, c.Kind, c.WS, f)
	if err != nil {
		return nil, true, err
	}
	out = make([]T, 0, len(docs))
	for _, d := range docs {
		var v T
		if json.Unmarshal(d.Data, &v) == nil {
			out = append(out, v)
		}
	}
	return out, true, nil
}

// matchDoc 是 Find 在内存里的实现（本地文件存储用）。
func matchDoc(d *Doc, f Find) bool {
	at := d.CreatedAt
	if f.TimeField != "" && (!f.Since.IsZero() || !f.Until.IsZero()) {
		var m map[string]json.RawMessage
		if json.Unmarshal(d.Data, &m) != nil || json.Unmarshal(m[f.TimeField], &at) != nil {
			return false
		}
	}
	if !f.Since.IsZero() && at.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && !at.Before(f.Until) {
		return false
	}
	if f.Text != "" && !strings.Contains(strings.ToLower(string(d.Data)), strings.ToLower(f.Text)) {
		return false
	}
	if len(f.Equal) == 0 && len(f.Prefix) == 0 {
		return true
	}
	var m map[string]any
	if json.Unmarshal(d.Data, &m) != nil {
		return false
	}
	text := func(k string) string {
		v, ok := m[k]
		if !ok || v == nil {
			return ""
		}
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	for k, v := range f.Equal {
		if text(k) != v {
			return false
		}
	}
	for k, v := range f.Prefix {
		if !strings.HasPrefix(text(k), v) {
			return false
		}
	}
	return true
}
