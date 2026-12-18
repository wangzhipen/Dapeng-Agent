package rag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Access 是一篇文档的可见范围。为空（没有限制）时空间里的所有人都能检索到。
//
// 有限制时，满足任一条件即可看到：角色不低于 MinRole；邮箱在 Users 里；是空间管理员（要能管理知识库）。
// 看不到的文档不会出现在检索结果、智能体的引用、文档列表和检索调试里。
type Access struct {
	MinRole   string    `json:"minRole,omitempty"` // member：只读成员看不到；admin：只有管理员能看到
	Users     []string  `json:"users,omitempty"`   // 额外允许的人（登录邮箱）
	UpdatedBy string    `json:"updatedBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// Restricted 表示设置了限制。
func (a Access) Restricted() bool { return a.MinRole != "" || len(a.Users) > 0 }

// Normalize 检查并整理可见范围：角色只能是 member / admin，邮箱去重、转小写。
func (a Access) Normalize() (Access, error) {
	switch a.MinRole {
	case "", "viewer":
		a.MinRole = ""
	case "member", "admin":
	default:
		return a, fmt.Errorf("可见范围的角色 %q 不对，只能是 member 或 admin", a.MinRole)
	}
	var users []string
	for _, u := range a.Users {
		u = strings.ToLower(strings.TrimSpace(u))
		if u == "" || slices.Contains(users, u) {
			continue
		}
		if !strings.Contains(u, "@") {
			return a, fmt.Errorf("%q 不是邮箱，指定人员请填同事的登录邮箱", u)
		}
		users = append(users, u)
	}
	if len(users) > 200 {
		return a, errors.New("指定人员最多 200 个，人数多时请按角色限制")
	}
	a.Users = users
	return a, nil
}

// Viewer 是正在检索知识库的人。服务端在每个空间级请求里放进 ctx，智能体、工作流、检索调试都从这里取。
type Viewer struct {
	Email string
	Role  string // viewer | member | admin
	Admin bool   // 空间管理员或平台管理员，能看到全部文档
}

type viewerKey struct{}

// WithViewer 把检索人放进 ctx。
func WithViewer(ctx context.Context, v Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, v)
}

// ViewerFrom 取出检索人。没有时（定时任务、Webhook、命令行）只能看到没有限制的文档。
func ViewerFrom(ctx context.Context) (Viewer, bool) {
	v, ok := ctx.Value(viewerKey{}).(Viewer)
	return v, ok
}

func roleRank(r string) int {
	switch r {
	case "admin":
		return 3
	case "member":
		return 2
	case "viewer":
		return 1
	}
	return 0
}

// Allows 判断某人能不能看到设置了这个可见范围的文档。
func (a Access) Allows(v Viewer, ok bool) bool {
	if !a.Restricted() {
		return true
	}
	if !ok {
		return false
	}
	if v.Admin {
		return true
	}
	if a.MinRole != "" && roleRank(v.Role) >= roleRank(a.MinRole) {
		return true
	}
	return v.Email != "" && slices.Contains(a.Users, strings.ToLower(v.Email))
}

// AttachAccess 让知识库把文档的可见范围保存在 col 里（按文档 ID），并读出已保存的设置。
// 可见范围和索引分开存，重建索引、换向量模型都不影响。
func (kb *KB) AttachAccess(ctx context.Context, col *store.Collection) error {
	kb.accessCol = col
	if col == nil {
		return nil
	}
	type rec struct {
		DocID string `json:"docId"`
		Access
	}
	recs, err := store.Load[rec](ctx, col, 0)
	if err != nil {
		return err
	}
	m := map[string]Access{}
	for _, r := range recs {
		if r.DocID != "" && r.Restricted() {
			m[r.DocID] = r.Access
		}
	}
	kb.mu.Lock()
	kb.access = m
	kb.mu.Unlock()
	return nil
}

// AccessOf 返回文档的可见范围。
func (kb *KB) AccessOf(docID string) Access {
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return kb.access[docID]
}

// SetAccess 修改文档的可见范围；传入没有限制的 Access 表示对所有人可见。
func (kb *KB) SetAccess(ctx context.Context, docID string, a Access) (Access, error) {
	if _, ok := kb.Doc(docID); !ok {
		return Access{}, ErrDocNotFound
	}
	a, err := a.Normalize()
	if err != nil {
		return Access{}, err
	}
	if kb.accessCol != nil {
		if !a.Restricted() {
			if err := kb.accessCol.Delete(ctx, docID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return Access{}, err
			}
		} else {
			a.UpdatedAt = time.Now().UTC()
			if err := kb.accessCol.Put(ctx, docID, struct {
				DocID string `json:"docId"`
				Access
			}{docID, a}); err != nil {
				return Access{}, err
			}
		}
	}
	kb.mu.Lock()
	if kb.access == nil {
		kb.access = map[string]Access{}
	}
	if a.Restricted() {
		kb.access[docID] = a
	} else {
		delete(kb.access, docID)
	}
	kb.mu.Unlock()
	return a, nil
}

// visibleFunc 返回一个判断函数：ctx 里的人能不能看到某篇文档。没有任何受限文档时返回 nil，调用方不用逐条判断。
func (kb *KB) visibleFunc(ctx context.Context) func(docID string) bool {
	kb.mu.RLock()
	if len(kb.access) == 0 {
		kb.mu.RUnlock()
		return nil
	}
	acc := make(map[string]Access, len(kb.access))
	for k, v := range kb.access {
		acc[k] = v
	}
	kb.mu.RUnlock()
	v, ok := ViewerFrom(ctx)
	return func(docID string) bool {
		a, restricted := acc[docID]
		return !restricted || a.Allows(v, ok)
	}
}

// CanSee 判断 ctx 里的人能不能看到这篇文档。
func (kb *KB) CanSee(ctx context.Context, docID string) bool {
	see := kb.visibleFunc(ctx)
	return see == nil || see(docID)
}

// VisibleDocuments 返回 ctx 里的人能看到的文档，并带上各自的可见范围。
func (kb *KB) VisibleDocuments(ctx context.Context) ([]Document, error) {
	docs, err := kb.Documents(ctx)
	if err != nil {
		return nil, err
	}
	see := kb.visibleFunc(ctx)
	out := docs[:0]
	for _, d := range docs {
		if see != nil && !see(d.ID) {
			continue
		}
		if a := kb.AccessOf(d.ID); a.Restricted() {
			d.Access = &a
		}
		d.Topics, d.Extra = kb.TopicsOf(d), kb.ExtraTopics(d.ID)
		out = append(out, d)
	}
	return out, nil
}

// forgetAccess 在删除文档时一并删除它的可见范围。
func (kb *KB) forgetAccess(ctx context.Context, docID string) {
	kb.mu.Lock()
	delete(kb.access, docID)
	kb.mu.Unlock()
	if kb.accessCol != nil {
		_ = kb.accessCol.Delete(ctx, docID)
	}
}
