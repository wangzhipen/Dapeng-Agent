package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func newService(t *testing.T) (*Service, store.Store) {
	t.Helper()
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}

func TestBootstrap(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	created, generated, err := s.Bootstrap(ctx, "Admin@Example.com", "")
	if err != nil || !created || len(generated) < 12 {
		t.Fatalf("首次启动应创建管理员并生成密码：%v %v %q", created, err, generated)
	}
	u, ok := s.UserByEmail("admin@example.com")
	if !ok || !u.SuperAdmin || !u.MustChangePassword {
		t.Fatalf("管理员：%+v", u)
	}
	if r, ok := s.RoleIn(u, DefaultWorkspace); !ok || r != RoleAdmin {
		t.Fatalf("管理员应是默认空间管理员：%v %v", r, ok)
	}
	// 第二次启动不再创建；重新加载后数据还在
	s2, err := New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	created, _, err = s2.Bootstrap(ctx, "other@example.com", "")
	if err != nil || created {
		t.Fatalf("已有用户时不应再创建：%v %v", created, err)
	}
	if _, ok := s2.UserByEmail("admin@example.com"); !ok {
		t.Fatal("重新加载后找不到管理员")
	}
	if len(s2.Workspaces()) != 1 {
		t.Fatalf("应只有默认空间：%+v", s2.Workspaces())
	}
}

func TestPasswordRules(t *testing.T) {
	for pw, ok := range map[string]bool{"short1": false, "abcdefgh": false, "12345678": false, "abcd1234": true, "密码是很长的中文1": true, strings.Repeat("a1", 40): false} {
		if err := CheckPassword(pw); (err == nil) != ok {
			t.Errorf("密码 %q：期望通过=%v，得到 %v", pw, ok, err)
		}
	}
}

func TestLoginSessionAndLockout(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	if _, _, err := s.Bootstrap(ctx, "a@x.com", "pass1234"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Login(ctx, "nobody@x.com", "pass1234", "1.1.1.1", ""); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("不存在的邮箱：%v", err)
	}
	token, u, err := s.Login(ctx, " A@X.com ", "pass1234", "1.1.1.1", "test")
	if err != nil || !strings.HasPrefix(token, "dps_") || u.PasswordHash != "" || u.LastLoginAt == nil {
		t.Fatalf("登录：%q %+v %v", token, u, err)
	}
	p, err := s.Authenticate(ctx, token)
	if err != nil || p.User.ID != u.ID || p.Via != "session" {
		t.Fatalf("会话认证：%+v %v", p, err)
	}
	// 过期
	now = now.Add(s.SessionTTL + time.Minute)
	if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("过期会话应失效：%v", err)
	}
	// 连续失败 5 次锁定，正确密码也进不去；15 分钟后恢复
	for i := 0; i < 5; i++ {
		if _, _, err := s.Login(ctx, "a@x.com", "wrong999", "2.2.2.2", ""); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("第 %d 次错误密码：%v", i+1, err)
		}
	}
	if _, _, err := s.Login(ctx, "a@x.com", "pass1234", "2.2.2.2", ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("应被锁定：%v", err)
	}
	if _, _, err := s.Login(ctx, "a@x.com", "pass1234", "3.3.3.3", ""); err != nil {
		t.Fatalf("其他 IP 不受影响：%v", err)
	}
	now = now.Add(16 * time.Minute)
	if _, _, err := s.Login(ctx, "a@x.com", "pass1234", "2.2.2.2", ""); err != nil {
		t.Fatalf("锁定应在 15 分钟后解除：%v", err)
	}
	// 登出
	token, _, _ = s.Login(ctx, "a@x.com", "pass1234", "1.1.1.1", "")
	if err := s.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("登出后会话应失效：%v", err)
	}
}

func TestUserManagement(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, _, err := s.Bootstrap(ctx, "root@x.com", "pass1234"); err != nil {
		t.Fatal(err)
	}
	root, _ := s.UserByEmail("root@x.com")
	if _, err := s.CreateUser(ctx, "ROOT@x.com", "", "pass1234", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("重复邮箱：%v", err)
	}
	if _, err := s.CreateUser(ctx, "bad-email", "", "pass1234", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("邮箱格式：%v", err)
	}
	bob, err := s.CreateUser(ctx, "bob@x.com", "Bob", "pass1234", false)
	if err != nil {
		t.Fatal(err)
	}
	// 最后一个平台管理员不能停用、降级或删除
	yes, no := true, false
	if _, err := s.UpdateUser(ctx, root.ID, UserPatch{Disabled: &yes}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("停用最后一个平台管理员：%v", err)
	}
	if _, err := s.UpdateUser(ctx, root.ID, UserPatch{SuperAdmin: &no}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("降级最后一个平台管理员：%v", err)
	}
	if err := s.DeleteUser(ctx, root.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("删除最后一个平台管理员：%v", err)
	}
	// 停用后登录和已有会话都失效
	token, _, _ := s.Login(ctx, "bob@x.com", "pass1234", "", "")
	if _, err := s.UpdateUser(ctx, bob.ID, UserPatch{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token); err == nil {
		t.Fatal("停用后已有会话应失效")
	}
	if _, _, err := s.Login(ctx, "bob@x.com", "pass1234", "", ""); !errors.Is(err, ErrDisabled) {
		t.Fatalf("停用后登录：%v", err)
	}
	// 重置密码后必须修改
	if _, err := s.UpdateUser(ctx, bob.ID, UserPatch{Disabled: &no, Password: ptr("reset5678")}); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.User(bob.ID); !u.MustChangePassword {
		t.Fatal("重置后应要求修改密码")
	}
	if err := s.ChangePassword(ctx, bob.ID, "wrong", "newpass99"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("旧密码错误：%v", err)
	}
	if err := s.ChangePassword(ctx, bob.ID, "reset5678", "newpass99"); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.User(bob.ID); u.MustChangePassword {
		t.Fatal("修改后不应再要求修改密码")
	}
	if _, _, err := s.Login(ctx, "bob@x.com", "newpass99", "", ""); err != nil {
		t.Fatalf("新密码登录：%v", err)
	}
}

func TestWorkspacesAndMembers(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	if _, _, err := s.Bootstrap(ctx, "root@x.com", "pass1234"); err != nil {
		t.Fatal(err)
	}
	alice, _ := s.CreateUser(ctx, "alice@x.com", "", "pass1234", false)
	bob, _ := s.CreateUser(ctx, "bob@x.com", "", "pass1234", false)
	ws, err := s.CreateWorkspace(ctx, "财务部", "报销和预算", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.RoleIn(alice, ws.ID); r != RoleAdmin {
		t.Fatalf("创建者应是管理员：%v", r)
	}
	if _, ok := s.RoleIn(bob, ws.ID); ok {
		t.Fatal("bob 还不是成员")
	}
	if _, ok := s.RoleIn(bob, DefaultWorkspace); ok {
		t.Fatal("新用户不应自动加入默认空间")
	}
	if err := s.SetMember(ctx, ws.ID, bob.ID, "owner"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("非法角色：%v", err)
	}
	if err := s.SetMember(ctx, ws.ID, bob.ID, RoleViewer); err != nil {
		t.Fatal(err)
	}
	if got := s.WorkspacesFor(bob); len(got) != 1 || got[0].ID != ws.ID || got[0].Role != RoleViewer {
		t.Fatalf("bob 的空间：%+v", got)
	}
	// 最后一个管理员不能降级或移出
	if err := s.SetMember(ctx, ws.ID, alice.ID, RoleMember); !errors.Is(err, ErrInvalid) {
		t.Fatalf("降级最后一个管理员：%v", err)
	}
	if err := s.RemoveMember(ctx, ws.ID, alice.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("移出最后一个管理员：%v", err)
	}
	if err := s.SetMember(ctx, ws.ID, bob.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveMember(ctx, ws.ID, alice.ID); err != nil {
		t.Fatalf("有两个管理员时可以移出一个：%v", err)
	}
	if ms := s.Members(ws.ID); len(ms) != 1 || ms[0].ID != bob.ID {
		t.Fatalf("成员：%+v", ms)
	}
	// 平台管理员在所有空间都是管理员
	root, _ := s.UserByEmail("root@x.com")
	if r, ok := s.RoleIn(root, ws.ID); !ok || r != RoleAdmin {
		t.Fatalf("平台管理员：%v %v", r, ok)
	}
	// 重新加载
	s2, _ := New(ctx, st)
	if r, ok := s2.RoleIn(bob, ws.ID); !ok || r != RoleAdmin {
		t.Fatalf("重新加载后 bob 的角色：%v %v", r, ok)
	}
	// 删除
	if err := s.DeleteWorkspace(ctx, DefaultWorkspace); !errors.Is(err, ErrInvalid) {
		t.Fatalf("默认空间不能删：%v", err)
	}
	if err := s.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.RoleIn(bob, ws.ID); ok {
		t.Fatal("删除后不应再有角色")
	}
	// 删除用户会移出所有空间
	if err := s.SetMember(ctx, DefaultWorkspace, alice.ID, RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, alice.ID); err != nil {
		t.Fatal(err)
	}
	for _, m := range s.Members(DefaultWorkspace) {
		if m.ID == alice.ID {
			t.Fatal("删除用户后仍是成员")
		}
	}
}

func TestAPIKeys(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	if _, _, err := s.Bootstrap(ctx, "root@x.com", "pass1234"); err != nil {
		t.Fatal(err)
	}
	bob, _ := s.CreateUser(ctx, "bob@x.com", "", "pass1234", false)
	k, token, err := s.CreateAPIKey(ctx, bob.ID, "CI 脚本")
	if err != nil || !strings.HasPrefix(token, "dpk_") || k.Hash != "" || !strings.HasPrefix(token, k.Prefix) {
		t.Fatalf("创建 Key：%+v %q %v", k, token, err)
	}
	if list := s.APIKeys(bob.ID); len(list) != 1 || list[0].Hash != "" {
		t.Fatalf("列表不应返回哈希：%+v", list)
	}
	p, err := s.Authenticate(ctx, token)
	if err != nil || p.User.ID != bob.ID || p.Via != "apikey" {
		t.Fatalf("Key 认证：%+v %v", p, err)
	}
	if _, err := s.Authenticate(ctx, token+"x"); err == nil {
		t.Fatal("错误的 Key 不应通过")
	}
	// 重新加载后仍然有效
	s2, _ := New(ctx, st)
	if _, err := s2.Authenticate(ctx, token); err != nil {
		t.Fatalf("重新加载后：%v", err)
	}
	// 别人不能删
	root, _ := s.UserByEmail("root@x.com")
	if err := s.DeleteAPIKey(ctx, root.ID, k.ID); err == nil {
		t.Fatal("不应能删除别人的 Key")
	}
	if err := s.DeleteAPIKey(ctx, bob.ID, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token); err == nil {
		t.Fatal("删除后 Key 应失效")
	}
}

func ptr[T any](v T) *T { return &v }

func init() { hashCost = 4 } // bcrypt.MinCost，测试里加快速度
