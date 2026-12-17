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
