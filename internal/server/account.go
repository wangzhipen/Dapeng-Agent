package server

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// ---------- 登录 ----------

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	ip := clientIP(r)
	if !s.allowLogin(w, ip) {
		return
	}
	token, u, err := s.App.Auth.Login(r.Context(), req.Email, req.Password, ip, r.UserAgent())
	e := audit.Entry{ActorID: u.ID, Actor: strings.ToLower(strings.TrimSpace(req.Email)), Action: "auth.login", IP: ip}
	if err != nil {
		e.Result, e.Detail = "failed", err.Error()
		s.App.Audit.Write(r.Context(), e)
		authErr(w, err)
		return
	}
	s.App.Audit.Write(r.Context(), e)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.App.Cfg.SecureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.App.Auth.SessionTTL.Seconds()),
	})
	writeJSON(w, 200, s.meBody(auth.Principal{User: u, Via: "session"}))
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(SessionCookie); err == nil && ck.Value != "" {
		if p, err := s.App.Auth.Authenticate(r.Context(), ck.Value); err == nil {
			s.App.Audit.Write(r.Context(), audit.Entry{ActorID: p.User.ID, Actor: actorName(p.User), Action: "auth.logout", IP: clientIP(r)})
		}
		_ = s.App.Auth.Logout(r.Context(), ck.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: s.App.Cfg.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- 当前用户 ----------

func (s *Server) meBody(p auth.Principal) map[string]any {
	ws := s.App.Auth.WorkspacesFor(p.User)
	if ws == nil {
		ws = []auth.MyWorkspace{}
	}
	return map[string]any{"user": p.User, "via": p.Via, "workspaces": ws, "defaultWorkspace": s.defaultWorkspace(p.User)}
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, s.meBody(c.P))
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if c.P.Via == "system" {
		writeErr(w, 400, errors.New("系统令牌没有密码"))
		return
	}
	err := s.App.Auth.ChangePassword(r.Context(), c.P.User.ID, req.OldPassword, req.NewPassword)
	c.audit(s, r, "user.change_password", c.P.User.Email, "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request, c *call) {
	keys := s.App.Auth.APIKeys(c.P.User.ID)
	if keys == nil {
		keys = []auth.APIKey{}
	}
	writeJSON(w, 200, keys)
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if c.P.Via != "session" {
		writeErr(w, 403, errors.New("请登录后在页面上创建 API Key"))
		return
	}
	k, token, err := s.App.Auth.CreateAPIKey(r.Context(), c.P.User.ID, req.Name)
	c.audit(s, r, "apikey.create", req.Name, "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"key": k, "token": token})
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request, c *call) {
	err := s.App.Auth.DeleteAPIKey(r.Context(), c.P.User.ID, r.PathValue("id"))
	c.audit(s, r, "apikey.delete", r.PathValue("id"), "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- 平台管理：用户 ----------

type userRow struct {
	auth.User
	Workspaces []auth.MyWorkspace `json:"workspaces"`
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request, c *call) {
	users := s.App.Auth.Users()
	out := make([]userRow, 0, len(users))
	for _, u := range users {
		row := userRow{User: u}
		if !u.SuperAdmin { // 平台管理员能进所有空间，不逐个列出
			row.Workspaces = s.App.Auth.WorkspacesFor(u)
		}
		out = append(out, row)
	}
	writeJSON(w, 200, out)
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Email      string    `json:"email"`
		Name       string    `json:"name"`
		Password   string    `json:"password"`
		SuperAdmin bool      `json:"superAdmin"`
		Workspace  string    `json:"workspace"`
		Role       auth.Role `json:"role"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Workspace != "" {
		if _, ok := s.App.Auth.Workspace(req.Workspace); !ok {
			writeErr(w, 400, errors.New("要加入的工作空间不存在"))
			return
		}
		if req.Role == "" {
			req.Role = auth.RoleMember
		}
		if !req.Role.Valid() {
			writeErr(w, 400, errors.New("角色只能是 admin / member / viewer"))
			return
		}
	}
	u, err := s.App.Auth.CreateUser(r.Context(), req.Email, req.Name, req.Password, req.SuperAdmin)
	if err == nil {
		// 管理员代设的密码只用于首次登录
		err = s.App.Auth.RequirePasswordChange(r.Context(), u.ID)
	}
	if err == nil && req.Workspace != "" {
		err = s.App.Auth.SetMember(r.Context(), req.Workspace, u.ID, req.Role)
	}
	detail := ""
	if req.SuperAdmin {
		detail = "平台管理员"
	}
	c.audit(s, r, "user.create", req.Email, detail, err)
	if err != nil {
		authErr(w, err)
		return
	}
	if req.Workspace != "" {
		in := *c
		in.WS = req.Workspace
		in.audit(s, r, "member.add", u.Email, string(req.Role), nil)
	}
	u, _ = s.App.Auth.User(u.ID)
	writeJSON(w, 201, u)
}

func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request, c *call) {
	var p auth.UserPatch
	if err := decode(r, &p); err != nil {
		writeErr(w, 400, err)
		return
	}
	id := r.PathValue("id")
	target := id
	if u, ok := s.App.Auth.User(id); ok {
		target = u.Email
	}
	var parts []string
	if p.Name != nil {
		parts = append(parts, "改名")
	}
	if p.SuperAdmin != nil {
		parts = append(parts, "平台管理员="+strconv.FormatBool(*p.SuperAdmin))
	}
	if p.Disabled != nil {
		parts = append(parts, "停用="+strconv.FormatBool(*p.Disabled))
	}
	if p.Password != nil {
		parts = append(parts, "重置密码")
	}
	u, err := s.App.Auth.UpdateUser(r.Context(), id, p)
	c.audit(s, r, "user.update", target, strings.Join(parts, "，"), err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) adminDeleteUser(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	if id == c.P.User.ID {
		writeErr(w, 400, errors.New("不能删除自己的账号"))
		return
	}
	target := id
	if u, ok := s.App.Auth.User(id); ok {
		target = u.Email
	}
	err := s.App.Auth.DeleteUser(r.Context(), id)
	c.audit(s, r, "user.delete", target, "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- 平台管理：工作空间 ----------

type workspaceRow struct {
	auth.Workspace
	Members int `json:"members"`
}

func (s *Server) adminWorkspaces(w http.ResponseWriter, r *http.Request, c *call) {
	all := s.App.Auth.Workspaces()
	out := make([]workspaceRow, 0, len(all))
	for _, ws := range all {
		out = append(out, workspaceRow{Workspace: ws, Members: len(s.App.Auth.Members(ws.ID))})
	}
	writeJSON(w, 200, out)
}

func (s *Server) adminCreateWorkspace(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	ws, err := s.App.Auth.CreateWorkspace(r.Context(), req.Name, req.Description, c.P.User.ID)
	c.WS = ws.ID
	c.audit(s, r, "workspace.create", req.Name, "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 201, ws)
}

func (s *Server) adminUpdateWorkspace(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	ws, err := s.App.Auth.UpdateWorkspace(r.Context(), r.PathValue("id"), req.Name, req.Description)
	c.audit(s, r, "workspace.update", r.PathValue("id"), req.Name, err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, ws)
}

func (s *Server) adminDeleteWorkspace(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	target := id
	ws, ok := s.App.Auth.Workspace(id)
	if !ok {
		writeErr(w, 404, errors.New("工作空间不存在"))
		return
	}
	target = ws.Name + "（" + id + "）"
	err := s.App.DeleteWorkspace(r.Context(), id)
	c.audit(s, r, "workspace.delete", target, "空间内的知识库、运行记录、提示词版本和审计日志已一并删除", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) adminAudit(w http.ResponseWriter, r *http.Request, c *call) {
	ws := r.URL.Query().Get("workspace")
	if ws == "" {
		ws = store.Global
	}
	s.listAudit(w, r, ws)
}

// ---------- 空间成员 ----------

func (s *Server) members(w http.ResponseWriter, r *http.Request, c *call) {
	ms := s.App.Auth.Members(c.WS)
	if ms == nil {
		ms = []auth.MemberInfo{}
	}
	if c.Role != auth.RoleAdmin { // 非管理员只看名字和角色
		for i := range ms {
			ms[i].LastLoginAt = nil
		}
	}
	writeJSON(w, 200, map[string]any{"members": ms, "role": c.Role, "workspace": c.WS})
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Email string    `json:"email"`
		Role  auth.Role `json:"role"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	if req.Role == "" {
		req.Role = auth.RoleMember
	}
	u, ok := s.App.Auth.UserByEmail(req.Email)
	if !ok {
		writeErr(w, 404, errors.New("这个邮箱还没有账号，请平台管理员先在「用户管理」里创建"))
		return
	}
	if _, exists := s.App.Auth.RoleIn(auth.User{ID: u.ID}, c.WS); exists {
		writeErr(w, 409, errors.New("已经是这个空间的成员，可以直接修改角色"))
		return
	}
	err := s.App.Auth.SetMember(r.Context(), c.WS, u.ID, req.Role)
	c.audit(s, r, "member.add", u.Email, string(req.Role), err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) updateMember(w http.ResponseWriter, r *http.Request, c *call) {
	var req struct {
		Role auth.Role `json:"role"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	id := r.PathValue("id")
	u, ok := s.App.Auth.User(id)
	if !ok {
		writeErr(w, 404, errors.New("用户不存在"))
		return
	}
	if _, member := s.App.Auth.RoleIn(auth.User{ID: id}, c.WS); !member {
		writeErr(w, 404, errors.New("不是这个空间的成员"))
		return
	}
	err := s.App.Auth.SetMember(r.Context(), c.WS, id, req.Role)
	c.audit(s, r, "member.update", u.Email, string(req.Role), err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, c *call) {
	id := r.PathValue("id")
	target := id
	if u, ok := s.App.Auth.User(id); ok {
		target = u.Email
	}
	err := s.App.Auth.RemoveMember(r.Context(), c.WS, id)
	c.audit(s, r, "member.remove", target, "", err)
	if err != nil {
		authErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) workspaceAudit(w http.ResponseWriter, r *http.Request, c *call) {
	s.listAudit(w, r, c.WS)
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, ws string) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	query := audit.Query{
		Workspace: ws,
		Action:    q.Get("action"),
		Actor:     q.Get("actor"),
		Result:    q.Get("result"),
		Keyword:   strings.TrimSpace(q.Get("q")),
		Limit:     limit,
	}
	var err error
	if query.Since, err = parseAuditTime(q.Get("since"), false); err != nil {
		writeErr(w, 400, err)
		return
	}
	if query.Until, err = parseAuditTime(q.Get("until"), true); err != nil {
		writeErr(w, 400, err)
		return
	}
	entries, err := s.App.Audit.List(r.Context(), query)
	if err != nil {
		authErr(w, err)
		return
	}
	if entries == nil {
		entries = []audit.Entry{}
	}
	if q.Get("format") == "csv" {
		writeAuditCSV(w, entries)
		return
	}
	writeJSON(w, 200, entries)
}

// parseAuditTime 接受 RFC3339 时间或 YYYY-MM-DD 日期（按 UTC）。end 为 true 时日期取当天结束。
func parseAuditTime(v string, end bool) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	t, err := time.Parse("2006-01-02", v)
	if err != nil {
		return time.Time{}, fmt.Errorf("时间格式不对：%s（应为 2026-01-31 或 RFC3339）", v)
	}
	if end {
		t = t.AddDate(0, 0, 1)
	}
	return t, nil
}

func writeAuditCSV(w http.ResponseWriter, entries []audit.Entry) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="audit-`+time.Now().UTC().Format("20060102-150405")+`.csv"`)
	_, _ = w.Write([]byte("\xEF\xBB\xBF")) // BOM，Excel 打开不乱码
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"时间(UTC)", "操作人", "操作人ID", "动作", "对象", "说明", "结果", "IP", "空间"})
	for _, e := range entries {
		_ = cw.Write([]string{e.Time.UTC().Format(time.RFC3339), csvSafe(e.Actor), e.ActorID, e.Action, csvSafe(e.Target), csvSafe(e.Detail), e.Result, e.IP, e.Workspace})
	}
	cw.Flush()
}

// csvSafe 防止表格软件把以 = + - @ 开头的内容当成公式执行。
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}
