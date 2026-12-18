// Package auth 管理账号、工作空间、成员角色、登录会话和 API Key。
//
// 权限模型：
//   - 平台管理员（SuperAdmin）：管理所有用户和工作空间，在任何空间里都按管理员处理。
//   - 工作空间角色：admin（管理成员、提示词和配置）、member（使用智能体、维护知识库、运行工作流、确认写操作）、
//     viewer（只读：查看和提问，不能确认写操作，也不能改任何东西）。
//
// 数据量不大（用户、空间、成员、Key），启动时全部加载到内存，写操作同步落库；
// 登录会话按需从存储读取，所以多个实例之间的登录状态是共享的。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/bcrypt"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// hashCost 是密码哈希强度，测试里调低以加快速度。
var hashCost = bcrypt.DefaultCost

// Role 是工作空间里的角色。
type Role string

const (
	RoleViewer Role = "viewer"
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
)

// Rank 用于比较角色高低。
func (r Role) Rank() int {
	switch r {
	case RoleAdmin:
		return 3
	case RoleMember:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// Valid 判断角色名是否合法。
func (r Role) Valid() bool { return r.Rank() > 0 }

// DefaultWorkspace 是首次启动时创建的工作空间 ID。
const DefaultWorkspace = "default"

// User 是一个账号。
type User struct {
	ID                 string     `json:"id"`
	Email              string     `json:"email"`
	Name               string     `json:"name"`
	PasswordHash       string     `json:"passwordHash,omitempty"`
	SuperAdmin         bool       `json:"superAdmin"`
	Disabled           bool       `json:"disabled"`
	MustChangePassword bool       `json:"mustChangePassword"`
	CreatedAt          time.Time  `json:"createdAt"`
	LastLoginAt        *time.Time `json:"lastLoginAt,omitempty"`
}

// Public 去掉密码哈希，用于返回给前端。
func (u User) Public() User {
	u.PasswordHash = ""
	return u
}

// Workspace 是一个工作空间：知识库、提示词版本、运行记录、审计日志都按空间隔离。
type Workspace struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	CreatedBy   string    `json:"createdBy,omitempty"`
}

// Member 是工作空间成员。
type Member struct {
	UserID  string    `json:"userId"`
	Role    Role      `json:"role"`
	AddedAt time.Time `json:"addedAt"`
}

// Session 是一次登录。ID 是令牌的 SHA-256，令牌本身不落库。
type Session struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	IP        string    `json:"ip,omitempty"`
	UserAgent string    `json:"userAgent,omitempty"`
}

// APIKey 供脚本和其他系统调用接口，权限与所属用户相同。只保存哈希，明文只在创建时返回一次。
type APIKey struct {
	ID         string     `json:"id"`
	UserID     string     `json:"userId"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Hash       string     `json:"hash,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

// Principal 是一次请求的调用者。
type Principal struct {
	User User
	Via  string // session | apikey | system
}

// 存储中的 kind。
const (
	kindUser      = "user"
	kindWorkspace = "workspace"
	kindMember    = "member"
	kindSession   = "session"
	kindAPIKey    = "apikey"
)

var (
	ErrUnauthorized   = errors.New("未登录或登录已过期")
	ErrBadCredentials = errors.New("邮箱或密码错误")
	ErrLocked         = errors.New("登录失败次数过多，请 15 分钟后再试")
	ErrDisabled       = errors.New("账号已停用，请联系管理员")
	ErrForbidden      = errors.New("没有权限")
	ErrNotFound       = errors.New("不存在")
	ErrConflict       = errors.New("已存在")
	ErrInvalid        = errors.New("参数不合法")
)

// Service 是账号服务。
type Service struct {
	st         store.Store
	SessionTTL time.Duration
	Now        func() time.Time

	mu         sync.RWMutex
	users      map[string]*User
	byEmail    map[string]string
	workspaces map[string]*Workspace
	members    map[string]map[string]*Member // workspace -> user -> member
	keys       map[string]*APIKey            // hash -> key

	failMu sync.Mutex
	fails  map[string]*failure
}

type failure struct {
	count int
	until time.Time
	last  time.Time
}

// New 加载全部账号数据。
func New(ctx context.Context, st store.Store) (*Service, error) {
	s := &Service{st: st, SessionTTL: 7 * 24 * time.Hour, Now: time.Now,
		users: map[string]*User{}, byEmail: map[string]string{}, workspaces: map[string]*Workspace{},
		members: map[string]map[string]*Member{}, keys: map[string]*APIKey{}, fails: map[string]*failure{}}
	users, err := store.Load[*User](ctx, store.Of(st, kindUser, store.Global), 0)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		s.users[u.ID] = u
		s.byEmail[normEmail(u.Email)] = u.ID
	}
	wss, err := store.Load[*Workspace](ctx, store.Of(st, kindWorkspace, store.Global), 0)
	if err != nil {
		return nil, err
	}
	for _, w := range wss {
		s.workspaces[w.ID] = w
		ms, err := store.Load[*Member](ctx, store.Of(st, kindMember, w.ID), 0)
		if err != nil {
			return nil, err
		}
		s.members[w.ID] = map[string]*Member{}
		for _, m := range ms {
			s.members[w.ID][m.UserID] = m
		}
	}
	keys, err := store.Load[*APIKey](ctx, store.Of(st, kindAPIKey, store.Global), 0)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		s.keys[k.Hash] = k
	}
	return s, nil
}

// Bootstrap 在没有任何用户时创建管理员和默认工作空间。password 为空时随机生成并返回，调用方负责提示一次。
func (s *Service) Bootstrap(ctx context.Context, email, password string) (created bool, generated string, err error) {
	s.mu.RLock()
	empty := len(s.users) == 0
	_, hasDefault := s.workspaces[DefaultWorkspace]
	s.mu.RUnlock()
	if !hasDefault {
		if _, err := s.createWorkspace(ctx, DefaultWorkspace, "默认空间", "首次启动时创建", ""); err != nil {
			return false, "", err
		}
	}
	if !empty {
		return false, "", nil
	}
	if email == "" {
		email = "admin@dapeng.local"
	}
	must := false
	if password == "" {
		password, must = randomPassword(), true
		generated = password
	}
	u, err := s.CreateUser(ctx, email, "管理员", password, true)
	if err != nil {
		return false, "", err
	}
	if must {
		if err := s.update(ctx, u.ID, func(u *User) { u.MustChangePassword = true }); err != nil {
			return false, "", err
		}
	}
	if err := s.SetMember(ctx, DefaultWorkspace, u.ID, RoleAdmin); err != nil {
		return false, "", err
	}
	return true, generated, nil
}

// ---------- 用户 ----------

var reEmail = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

func normEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// CheckPassword 校验密码强度：至少 8 位，同时包含字母和数字。
func CheckPassword(pw string) error {
	if len([]rune(pw)) < 8 {
		return fmt.Errorf("%w: 密码至少 8 位", ErrInvalid)
	}
	var letter, digit bool
	for _, r := range pw {
		switch {
		case unicode.IsLetter(r):
			letter = true
		case unicode.IsDigit(r):
			digit = true
		}
	}
	if !letter || !digit {
		return fmt.Errorf("%w: 密码需要同时包含字母和数字", ErrInvalid)
	}
	if len(pw) > 72 {
		return fmt.Errorf("%w: 密码不能超过 72 个字节", ErrInvalid)
	}
	return nil
}

// CreateUser 新建用户。
func (s *Service) CreateUser(ctx context.Context, email, name, password string, superAdmin bool) (User, error) {
	email = normEmail(email)
	if !reEmail.MatchString(email) {
		return User{}, fmt.Errorf("%w: 邮箱格式不对", ErrInvalid)
	}
	if err := CheckPassword(password); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), hashCost)
	if err != nil {
		return User{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = strings.SplitN(email, "@", 2)[0]
	}
	u := &User{ID: newID("u_"), Email: email, Name: strings.TrimSpace(name), PasswordHash: string(hash), SuperAdmin: superAdmin, CreatedAt: s.Now().UTC()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byEmail[email]; ok {
		return User{}, fmt.Errorf("%w: 邮箱 %s 已被使用", ErrConflict, email)
	}
	if err := s.st.Put(ctx, kindUser, store.Global, u.ID, u); err != nil {
		return User{}, err
	}
	s.users[u.ID] = u
	s.byEmail[email] = u.ID
	return u.Public(), nil
}

// Users 返回全部用户（按创建时间）。
func (s *Service) Users() []User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u.Public())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// User 返回一个用户。
func (s *Service) User(id string) (User, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[id]
	if !ok {
		return User{}, false
	}
	return u.Public(), true
}

// UserByEmail 按邮箱查找用户。
func (s *Service) UserByEmail(email string) (User, bool) {
	s.mu.RLock()
	id, ok := s.byEmail[normEmail(email)]
	s.mu.RUnlock()
	if !ok {
		return User{}, false
	}
	return s.User(id)
}

func (s *Service) update(ctx context.Context, id string, fn func(u *User)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return ErrNotFound
	}
	c := *u
	fn(&c)
	if err := s.st.Put(ctx, kindUser, store.Global, c.ID, &c); err != nil {
		return err
	}
	*u = c
	return nil
}

// UserPatch 是管理员能修改的用户字段。
type UserPatch struct {
	Name       *string `json:"name"`
	SuperAdmin *bool   `json:"superAdmin"`
	Disabled   *bool   `json:"disabled"`
	Password   *string `json:"password"` // 管理员重置密码，用户下次登录需修改
}

// UpdateUser 修改用户；不允许停用或降级最后一个可用的平台管理员。
func (s *Service) UpdateUser(ctx context.Context, id string, p UserPatch) (User, error) {
	var hash string
	if p.Password != nil {
		if err := CheckPassword(*p.Password); err != nil {
			return User{}, err
		}
		b, err := bcrypt.GenerateFromPassword([]byte(*p.Password), hashCost)
		if err != nil {
			return User{}, err
		}
		hash = string(b)
	}
	if (p.SuperAdmin != nil && !*p.SuperAdmin) || (p.Disabled != nil && *p.Disabled) {
		if s.isLastSuperAdmin(id) {
			return User{}, fmt.Errorf("%w: 至少要保留一个可用的平台管理员", ErrInvalid)
		}
	}
	err := s.update(ctx, id, func(u *User) {
		if p.Name != nil && strings.TrimSpace(*p.Name) != "" {
			u.Name = strings.TrimSpace(*p.Name)
		}
		if p.SuperAdmin != nil {
			u.SuperAdmin = *p.SuperAdmin
		}
		if p.Disabled != nil {
			u.Disabled = *p.Disabled
		}
		if hash != "" {
			u.PasswordHash, u.MustChangePassword = hash, true
		}
	})
	if err != nil {
		return User{}, err
	}
	if (p.Disabled != nil && *p.Disabled) || hash != "" {
		_ = s.RevokeSessions(ctx, id) // 停用或重置密码后，已登录的会话全部失效
	}
	u, _ := s.User(id)
	return u, nil
}

func (s *Service) isLastSuperAdmin(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[id]
	if !ok || !u.SuperAdmin || u.Disabled {
		return false
	}
	for _, o := range s.users {
		if o.ID != id && o.SuperAdmin && !o.Disabled {
			return false
		}
	}
	return true
}

// DeleteUser 删除用户，同时移除其成员关系、会话和 API Key。
func (s *Service) DeleteUser(ctx context.Context, id string) error {
	if s.isLastSuperAdmin(id) {
		return fmt.Errorf("%w: 至少要保留一个可用的平台管理员", ErrInvalid)
	}
	s.mu.Lock()
	u, ok := s.users[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	var wsIDs []string
	for ws, ms := range s.members {
		if _, ok := ms[id]; ok {
			wsIDs = append(wsIDs, ws)
		}
	}
	var keyHashes []string
	for h, k := range s.keys {
		if k.UserID == id {
			keyHashes = append(keyHashes, h)
		}
	}
	s.mu.Unlock()
	for _, ws := range wsIDs {
		if err := s.RemoveMember(ctx, ws, id); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	for _, h := range keyHashes {
		s.mu.RLock()
		k := s.keys[h]
		s.mu.RUnlock()
		if k != nil {
			_ = s.DeleteAPIKey(ctx, id, k.ID)
		}
	}
	_ = s.RevokeSessions(ctx, id)
	if err := s.st.Delete(ctx, kindUser, store.Global, id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.users, id)
	delete(s.byEmail, normEmail(u.Email))
	s.mu.Unlock()
	return nil
}

// RequirePasswordChange 让用户下次登录后必须先改密码（管理员代建账号时使用）。
func (s *Service) RequirePasswordChange(ctx context.Context, id string) error {
	return s.update(ctx, id, func(u *User) { u.MustChangePassword = true })
}

// ChangePassword 用户自己改密码，需要提供旧密码。
func (s *Service) ChangePassword(ctx context.Context, id, oldPw, newPw string) error {
	s.mu.RLock()
	u, ok := s.users[id]
	var hash string
	if ok {
		hash = u.PasswordHash
	}
	s.mu.RUnlock()
	if !ok {
		return ErrNotFound
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(oldPw)) != nil {
		return fmt.Errorf("%w: 原密码不正确", ErrInvalid)
	}
	if oldPw == newPw {
		return fmt.Errorf("%w: 新密码不能和原密码相同", ErrInvalid)
	}
	if err := CheckPassword(newPw); err != nil {
		return err
	}
	b, err := bcrypt.GenerateFromPassword([]byte(newPw), hashCost)
	if err != nil {
		return err
	}
	return s.update(ctx, id, func(u *User) { u.PasswordHash, u.MustChangePassword = string(b), false })
}

// ---------- 登录 ----------

// Login 校验邮箱密码并创建会话，返回令牌明文（只此一次）。同一邮箱 + IP 连续失败 5 次锁定 15 分钟。
func (s *Service) Login(ctx context.Context, email, password, ip, ua string) (string, User, error) {
	email = normEmail(email)
	key := email + "|" + ip
	if s.locked(key) {
		return "", User{}, ErrLocked
	}
	s.mu.RLock()
	id, ok := s.byEmail[email]
	var u User
	if ok {
		u = *s.users[id]
	}
	s.mu.RUnlock()
	hash := u.PasswordHash
	if !ok {
		// 用户不存在时也做一次哈希比较，避免通过响应时间判断邮箱是否注册过
		hash = dummyHash
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil || !ok {
		s.fail(key)
		return "", User{}, ErrBadCredentials
	}
	if u.Disabled {
		return "", User{}, ErrDisabled
	}
	s.clearFail(key)
	token := "dps_" + randomHex(24)
	now := s.Now().UTC()
	sess := &Session{ID: hashToken(token), UserID: u.ID, CreatedAt: now, ExpiresAt: now.Add(s.SessionTTL), IP: ip, UserAgent: truncate(ua, 200)}
	if err := s.st.Put(ctx, kindSession, store.Global, sess.ID, sess); err != nil {
		return "", User{}, err
	}
	_ = s.update(ctx, u.ID, func(x *User) { x.LastLoginAt = &now })
	u.LastLoginAt = &now
	return token, u.Public(), nil
}

// ExternalLogin 是企业单点登录（OIDC）验证过身份后的登录参数。
type ExternalLogin struct {
	Email, Name, IP, UA string
	// AutoCreate 为 true 时，第一次登录的人自动建账号并加入 Workspace（角色 Role）；否则要先由管理员添加。
	AutoCreate bool
	Workspace  string
	Role       Role
}

// LoginExternal 给已经由身份提供方验证过的邮箱创建会话（不校验密码），返回令牌明文；created 表示新建了账号。
// 自动建的账号密码是随机的，只能用单点登录进来，管理员可以在用户管理里重置密码。
func (s *Service) LoginExternal(ctx context.Context, in ExternalLogin) (token string, u User, created bool, err error) {
	email := normEmail(in.Email)
	if !reEmail.MatchString(email) {
		return "", User{}, false, fmt.Errorf("%w: 身份提供方没有给出有效邮箱", ErrInvalid)
	}
	var ok bool
	if u, ok = s.UserByEmail(email); !ok {
		if !in.AutoCreate {
			return "", User{}, false, fmt.Errorf("%w：%s 还没有平台账号，请联系管理员添加", ErrBadCredentials, email)
		}
		if u, err = s.CreateUser(ctx, email, in.Name, randomPassword(), false); err != nil {
			return "", User{}, false, err
		}
		created = true
		ws, role := in.Workspace, in.Role
		if ws == "" {
			ws = DefaultWorkspace
		}
		if !role.Valid() {
			role = RoleViewer
		}
		if err := s.SetMember(ctx, ws, u.ID, role); err != nil && !errors.Is(err, ErrNotFound) {
			return "", User{}, true, err
		}
	}
	s.mu.RLock()
	full := *s.users[u.ID]
	s.mu.RUnlock()
	if full.Disabled {
		return "", User{}, created, ErrDisabled
	}
	token = "dps_" + randomHex(24)
	now := s.Now().UTC()
	sess := &Session{ID: hashToken(token), UserID: full.ID, CreatedAt: now, ExpiresAt: now.Add(s.SessionTTL), IP: in.IP, UserAgent: truncate(in.UA, 200)}
	if err := s.st.Put(ctx, kindSession, store.Global, sess.ID, sess); err != nil {
		return "", User{}, created, err
	}
	_ = s.update(ctx, full.ID, func(x *User) { x.LastLoginAt = &now })
	full.LastLoginAt = &now
	return token, full.Public(), created, nil
}

var dummyHash, _ = func() (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte("dummy-password-1"), bcrypt.DefaultCost)
	return string(b), err
}()

func (s *Service) locked(key string) bool {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	f := s.fails[key]
	return f != nil && s.Now().Before(f.until)
}

func (s *Service) fail(key string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	now := s.Now()
	f := s.fails[key]
	if f == nil || now.Sub(f.last) > 15*time.Minute {
		f = &failure{}
		s.fails[key] = f
	}
	f.count++
	f.last = now
	if f.count >= 5 {
		f.until = now.Add(15 * time.Minute)
		f.count = 0
	}
	if len(s.fails) > 10000 { // 防止被大量随机邮箱撑爆内存
		for k, v := range s.fails {
			if now.Sub(v.last) > 15*time.Minute {
				delete(s.fails, k)
			}
		}
	}
}

func (s *Service) clearFail(key string) {
	s.failMu.Lock()
	delete(s.fails, key)
	s.failMu.Unlock()
}

// Logout 让令牌失效。
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.st.Delete(ctx, kindSession, store.Global, hashToken(token))
}

// RevokeSessions 让某个用户的所有登录失效。
func (s *Service) RevokeSessions(ctx context.Context, userID string) error {
	docs, err := store.Load[*Session](ctx, store.Of(s.st, kindSession, store.Global), 0)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if d.UserID == userID {
			if err := s.st.Delete(ctx, kindSession, store.Global, d.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Authenticate 识别令牌：登录会话（dps_）或 API Key（dpk_）。
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, error) {
	token = strings.TrimSpace(token)
	switch {
	case strings.HasPrefix(token, "dps_"):
		var sess Session
		if err := s.st.Get(ctx, kindSession, store.Global, hashToken(token), &sess); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return Principal{}, ErrUnauthorized
			}
			return Principal{}, err
		}
		if s.Now().After(sess.ExpiresAt) {
			_ = s.st.Delete(ctx, kindSession, store.Global, sess.ID)
			return Principal{}, ErrUnauthorized
		}
		return s.principal(sess.UserID, "session")
	case strings.HasPrefix(token, "dpk_"):
		h := hashToken(token)
		s.mu.RLock()
		k := s.keys[h]
		s.mu.RUnlock()
		if k == nil {
			return Principal{}, ErrUnauthorized
		}
		now := s.Now().UTC()
		if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) > time.Minute { // 降低写入频率
			s.mu.Lock()
			k.LastUsedAt = &now
			c := *k
			s.mu.Unlock()
			_ = s.st.Put(ctx, kindAPIKey, store.Global, c.ID, &c)
		}
		return s.principal(k.UserID, "apikey")
	}
	return Principal{}, ErrUnauthorized
}

func (s *Service) principal(userID, via string) (Principal, error) {
	s.mu.RLock()
	u, ok := s.users[userID]
	s.mu.RUnlock()
	if !ok {
		return Principal{}, ErrUnauthorized
	}
	if u.Disabled {
		return Principal{}, ErrDisabled
	}
	return Principal{User: u.Public(), Via: via}, nil
}

// SystemPrincipal 是 AUTH_TOKEN 对应的调用者：用于运维脚本和 CI，具有平台管理员权限。
func SystemPrincipal() Principal {
	return Principal{User: User{ID: "system", Name: "系统令牌", SuperAdmin: true}, Via: "system"}
}

// ---------- API Key ----------

// CreateAPIKey 为用户创建 Key，返回明文（只此一次）。
func (s *Service) CreateAPIKey(ctx context.Context, userID, name string) (APIKey, string, error) {
	if _, ok := s.User(userID); !ok {
		return APIKey{}, "", ErrNotFound
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return APIKey{}, "", fmt.Errorf("%w: 请填写用途", ErrInvalid)
	}
	token := "dpk_" + randomHex(24)
	k := &APIKey{ID: newID("k_"), UserID: userID, Name: truncate(name, 60), Prefix: token[:10], Hash: hashToken(token), CreatedAt: s.Now().UTC()}
	if err := s.st.Put(ctx, kindAPIKey, store.Global, k.ID, k); err != nil {
		return APIKey{}, "", err
	}
	s.mu.Lock()
	s.keys[k.Hash] = k
	s.mu.Unlock()
	out := *k
	out.Hash = ""
	return out, token, nil
}

// APIKeys 列出用户的 Key（不含哈希）。
func (s *Service) APIKeys(userID string) []APIKey {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []APIKey
	for _, k := range s.keys {
		if k.UserID == userID {
			c := *k
			c.Hash = ""
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// DeleteAPIKey 删除用户自己的 Key。
func (s *Service) DeleteAPIKey(ctx context.Context, userID, keyID string) error {
	s.mu.RLock()
	var hit *APIKey
	for _, k := range s.keys {
		if k.ID == keyID && k.UserID == userID {
			hit = k
		}
	}
	s.mu.RUnlock()
	if hit == nil {
		return ErrNotFound
	}
	if err := s.st.Delete(ctx, kindAPIKey, store.Global, keyID); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.keys, hit.Hash)
	s.mu.Unlock()
	return nil
}

// ---------- 工作空间与成员 ----------

// CreateWorkspace 新建工作空间，创建者自动成为管理员。
func (s *Service) CreateWorkspace(ctx context.Context, name, desc, creator string) (Workspace, error) {
	w, err := s.createWorkspace(ctx, newID("ws_"), name, desc, creator)
	if err != nil {
		return Workspace{}, err
	}
	if creator != "" && creator != "system" {
		if err := s.SetMember(ctx, w.ID, creator, RoleAdmin); err != nil {
			return Workspace{}, err
		}
	}
	return w, nil
}

func (s *Service) createWorkspace(ctx context.Context, id, name, desc, creator string) (Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Workspace{}, fmt.Errorf("%w: 请填写空间名称", ErrInvalid)
	}
	w := &Workspace{ID: id, Name: truncate(name, 60), Description: truncate(strings.TrimSpace(desc), 200), CreatedAt: s.Now().UTC(), CreatedBy: creator}
	if err := s.st.Put(ctx, kindWorkspace, store.Global, w.ID, w); err != nil {
		return Workspace{}, err
	}
	s.mu.Lock()
	s.workspaces[w.ID] = w
	if s.members[w.ID] == nil {
		s.members[w.ID] = map[string]*Member{}
	}
	s.mu.Unlock()
	return *w, nil
}

// UpdateWorkspace 修改名称和说明。
func (s *Service) UpdateWorkspace(ctx context.Context, id, name, desc string) (Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[id]
	if !ok {
		return Workspace{}, ErrNotFound
	}
	c := *w
	if strings.TrimSpace(name) != "" {
		c.Name = truncate(strings.TrimSpace(name), 60)
	}
	c.Description = truncate(strings.TrimSpace(desc), 200)
	if err := s.st.Put(ctx, kindWorkspace, store.Global, c.ID, &c); err != nil {
		return Workspace{}, err
	}
	*w = c
	return c, nil
}

// DeleteWorkspace 删除工作空间记录和成员关系（空间内的业务数据由调用方清理）。默认空间不能删除。
func (s *Service) DeleteWorkspace(ctx context.Context, id string) error {
	if id == DefaultWorkspace {
		return fmt.Errorf("%w: 默认空间不能删除", ErrInvalid)
	}
	s.mu.RLock()
	_, ok := s.workspaces[id]
	s.mu.RUnlock()
	if !ok {
		return ErrNotFound
	}
	if err := s.st.Delete(ctx, kindWorkspace, store.Global, id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.workspaces, id)
	delete(s.members, id)
	s.mu.Unlock()
	return nil
}

// Workspace 返回一个工作空间。
func (s *Service) Workspace(id string) (Workspace, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	w, ok := s.workspaces[id]
	if !ok {
		return Workspace{}, false
	}
	return *w, true
}

// Workspaces 返回全部工作空间。
func (s *Service) Workspaces() []Workspace {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Workspace, 0, len(s.workspaces))
	for _, w := range s.workspaces {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == DefaultWorkspace || out[j].ID == DefaultWorkspace {
			return out[i].ID == DefaultWorkspace
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// MyWorkspace 是用户可访问的空间和其中的角色。
type MyWorkspace struct {
	Workspace
	Role Role `json:"role"`
}

// WorkspacesFor 返回用户能访问的空间；平台管理员能访问全部，角色按管理员。
func (s *Service) WorkspacesFor(u User) []MyWorkspace {
	var out []MyWorkspace
	for _, w := range s.Workspaces() {
		if r, ok := s.RoleIn(u, w.ID); ok {
			out = append(out, MyWorkspace{Workspace: w, Role: r})
		}
	}
	return out
}

// RoleIn 返回用户在空间里的角色。
func (s *Service) RoleIn(u User, ws string) (Role, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.workspaces[ws]; !ok {
		return "", false
	}
	if u.SuperAdmin {
		return RoleAdmin, true
	}
	if m, ok := s.members[ws][u.ID]; ok {
		return m.Role, true
	}
	return "", false
}

// SetMember 添加成员或修改角色。不允许把空间里最后一个管理员降级。
func (s *Service) SetMember(ctx context.Context, ws, userID string, role Role) error {
	if !role.Valid() {
		return fmt.Errorf("%w: 角色只能是 admin / member / viewer", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[ws]; !ok {
		return ErrNotFound
	}
	if _, ok := s.users[userID]; !ok {
		return ErrNotFound
	}
	ms := s.members[ws]
	if old, ok := ms[userID]; ok && old.Role == RoleAdmin && role != RoleAdmin && s.adminCountLocked(ws) == 1 {
		return fmt.Errorf("%w: 空间里至少要保留一个管理员", ErrInvalid)
	}
	m := &Member{UserID: userID, Role: role, AddedAt: s.Now().UTC()}
	if old, ok := ms[userID]; ok {
		m.AddedAt = old.AddedAt
	}
	if err := s.st.Put(ctx, kindMember, ws, userID, m); err != nil {
		return err
	}
	ms[userID] = m
	return nil
}

func (s *Service) adminCountLocked(ws string) int {
	n := 0
	for _, m := range s.members[ws] {
		if m.Role == RoleAdmin {
			n++
		}
	}
	return n
}

// RemoveMember 移出成员。
func (s *Service) RemoveMember(ctx context.Context, ws, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.members[ws][userID]
	if !ok {
		return ErrNotFound
	}
	if m.Role == RoleAdmin && s.adminCountLocked(ws) == 1 {
		if u := s.users[userID]; u == nil || !u.Disabled {
			return fmt.Errorf("%w: 空间里至少要保留一个管理员", ErrInvalid)
		}
	}
	if err := s.st.Delete(ctx, kindMember, ws, userID); err != nil {
		return err
	}
	delete(s.members[ws], userID)
	return nil
}

// MemberInfo 是成员列表的一行。
type MemberInfo struct {
	User
	Role    Role      `json:"role"`
	AddedAt time.Time `json:"addedAt"`
}

// Members 列出空间成员。
func (s *Service) Members(ws string) []MemberInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []MemberInfo
	for uid, m := range s.members[ws] {
		if u, ok := s.users[uid]; ok {
			out = append(out, MemberInfo{User: u.Public(), Role: m.Role, AddedAt: m.AddedAt})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role.Rank() != out[j].Role.Rank() {
			return out[i].Role.Rank() > out[j].Role.Rank()
		}
		return out[i].AddedAt.Before(out[j].AddedAt)
	})
	return out
}

// ---------- 工具函数 ----------

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newID(prefix string) string { return prefix + randomHex(6) }

func randomPassword() string {
	const letters = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ"
	const digits = "23456789"
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 16)
	for i := range b {
		set := letters
		if i%4 == 3 {
			set = digits
		}
		out[i] = set[int(b[i])%len(set)]
	}
	return string(out)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
