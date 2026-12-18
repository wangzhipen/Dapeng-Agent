package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
)

// 企业单点登录（OpenID Connect，授权码 + PKCE）：对接 Keycloak、Authing、Okta、Azure AD、飞书/钉钉的 OIDC 等。
// 环境变量：
//
//	OIDC_ISSUER          身份提供方地址，例如 https://sso.example.com/realms/corp（必填，启用开关）
//	OIDC_CLIENT_ID       客户端 ID（必填）
//	OIDC_CLIENT_SECRET   客户端密钥（机密客户端必填）
//	OIDC_NAME            登录页按钮上的名字，默认「企业账号」
//	OIDC_REDIRECT_URL    回调地址，默认 <访问地址>/api/auth/oidc/callback，要在身份提供方登记
//	OIDC_AUTO_CREATE     true 时第一次登录自动建账号（默认 false：要先由管理员添加同邮箱的账号）
//	OIDC_DEFAULT_ROLE    自动建账号时在默认空间的角色，默认 viewer
//	OIDC_ALLOWED_DOMAINS 只允许这些邮箱域名登录，逗号分隔，例如 example.com,example.cn
//	OIDC_SCOPES          默认 openid email profile
//
// id_token 是服务端直接通过 TLS 从令牌端点拿到的，按 OIDC Core 3.1.3.7 用 TLS 校验签发方，
// 这里检查 iss、aud、exp 和 nonce，不再单独验签。

type oidcConfig struct {
	Issuer, ClientID, ClientSecret, Name, RedirectURL string
	AutoCreate                                        bool
	Role                                              auth.Role
	Domains                                           []string
	Scopes                                            string
}

func oidcFromEnv() *oidcConfig {
	get := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	c := &oidcConfig{Issuer: strings.TrimRight(get("OIDC_ISSUER"), "/"), ClientID: get("OIDC_CLIENT_ID"), ClientSecret: get("OIDC_CLIENT_SECRET"),
		Name: get("OIDC_NAME"), RedirectURL: get("OIDC_REDIRECT_URL"), AutoCreate: get("OIDC_AUTO_CREATE") == "true",
		Role: auth.Role(get("OIDC_DEFAULT_ROLE")), Scopes: get("OIDC_SCOPES")}
	if c.Issuer == "" || c.ClientID == "" {
		return nil
	}
	if c.Name == "" {
		c.Name = "企业账号"
	}
	if !c.Role.Valid() {
		c.Role = auth.RoleViewer
	}
	if c.Scopes == "" {
		c.Scopes = "openid email profile"
	}
	for _, d := range strings.Split(get("OIDC_ALLOWED_DOMAINS"), ",") {
		if d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@")); d != "" {
			c.Domains = append(c.Domains, d)
		}
	}
	return c
}

type oidcDiscovery struct {
	Issuer   string `json:"issuer"`
	Auth     string `json:"authorization_endpoint"`
	Token    string `json:"token_endpoint"`
	UserInfo string `json:"userinfo_endpoint"`
}

// oidcProvider 缓存发现文档（1 小时）。
type oidcProvider struct {
	cfg    *oidcConfig
	client *http.Client
	mu     sync.Mutex
	disc   *oidcDiscovery
	at     time.Time
}

func (p *oidcProvider) discovery(ctx context.Context) (*oidcDiscovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disc != nil && time.Since(p.at) < time.Hour {
		return p.disc, nil
	}
	var d oidcDiscovery
	if err := p.getJSON(ctx, p.cfg.Issuer+"/.well-known/openid-configuration", "", &d); err != nil {
		return nil, fmt.Errorf("读取身份提供方配置失败：%w", err)
	}
	if strings.TrimRight(d.Issuer, "/") != p.cfg.Issuer || d.Auth == "" || d.Token == "" {
		return nil, fmt.Errorf("身份提供方配置不对：issuer=%q", d.Issuer)
	}
	for _, u := range []string{d.Auth, d.Token, d.UserInfo} {
		if u != "" && !secureURL(u) {
			return nil, fmt.Errorf("身份提供方地址 %s 不是 HTTPS", u)
		}
	}
	p.disc, p.at = &d, time.Now()
	return p.disc, nil
}

func (p *oidcProvider) getJSON(ctx context.Context, u, bearer string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s 返回 %d：%s", u, resp.StatusCode, truncateRunes(string(body), 200))
	}
	return json.Unmarshal(body, v)
}

// secureURL 只允许 HTTPS；本机地址（开发、测试）允许 HTTP。
func secureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	return u.Scheme == "http" && (h == "localhost" || (ip != nil && ip.IsLoopback()))
}

const oidcCookie = "dp_oidc"

func randB64(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) oidcRedirectURL(r *http.Request) string {
	if s.oidc.cfg.RedirectURL != "" {
		return s.oidc.cfg.RedirectURL
	}
	scheme := "http"
	if r.TLS != nil || (s.App.Cfg.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/api/auth/oidc/callback"
}

// authOptions 告诉登录页有哪些登录方式（不需要登录）。
func (s *Server) authOptions(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"password": true}
	if s.oidc != nil {
		out["oidc"] = map[string]string{"name": s.oidc.cfg.Name, "url": "/api/auth/oidc/start"}
	}
	writeJSON(w, 200, out)
}

// oidcStart 跳到身份提供方登录。state、nonce、PKCE 校验码放在 10 分钟有效的 HttpOnly Cookie 里。
func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeErr(w, 404, errors.New("没有配置单点登录"))
		return
	}
	d, err := s.oidc.discovery(r.Context())
	if err != nil {
		s.oidcFail(w, r, "", err)
		return
	}
	state, nonce, verifier := randB64(18), randB64(18), randB64(32)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {s.oidc.cfg.ClientID},
		"redirect_uri":          {s.oidcRedirectURL(r)},
		"scope":                 {s.oidc.cfg.Scopes},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: state + "." + nonce + "." + verifier, Path: "/api/auth/oidc/", HttpOnly: true,
		Secure: s.App.Cfg.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	sep := "?"
	if strings.Contains(d.Auth, "?") {
		sep = "&"
	}
	http.Redirect(w, r, d.Auth+sep+q.Encode(), http.StatusFound)
}

// oidcCallback 身份提供方回调：校验 state，用授权码换令牌，校验 id_token，按邮箱登录。
func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeErr(w, 404, errors.New("没有配置单点登录"))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: "/api/auth/oidc/", HttpOnly: true, Secure: s.App.Cfg.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		s.oidcFail(w, r, "", fmt.Errorf("身份提供方返回错误：%s %s", e, q.Get("error_description")))
		return
	}
	ck, err := r.Cookie(oidcCookie)
	parts := []string{}
	if err == nil {
		parts = strings.Split(ck.Value, ".")
	}
	if len(parts) != 3 || q.Get("state") == "" || q.Get("state") != parts[0] {
		s.oidcFail(w, r, "", errors.New("登录状态校验失败或已过期，请重新登录"))
		return
	}
	nonce, verifier := parts[1], parts[2]
	if !s.allowLogin(w, clientIP(r)) {
		return
	}
	claims, err := s.oidcExchange(r, q.Get("code"), nonce, verifier)
	if err != nil {
		s.oidcFail(w, r, claims.Email, err)
		return
	}
	token, u, created, err := s.App.Auth.LoginExternal(r.Context(), auth.ExternalLogin{Email: claims.Email, Name: claims.Name, IP: clientIP(r), UA: r.UserAgent(),
		AutoCreate: s.oidc.cfg.AutoCreate, Workspace: auth.DefaultWorkspace, Role: s.oidc.cfg.Role})
	if err != nil {
		s.oidcFail(w, r, claims.Email, err)
		return
	}
	detail := "单点登录"
	if created {
		detail = fmt.Sprintf("单点登录，首次登录自动建账号（默认空间 %s）", s.oidc.cfg.Role)
	}
	s.App.Audit.Write(r.Context(), audit.Entry{ActorID: u.ID, Actor: u.Email, Action: "auth.login", Detail: detail, IP: clientIP(r)})
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: s.App.Cfg.SecureCookie,
		SameSite: http.SameSiteLaxMode, MaxAge: int(s.App.Auth.SessionTTL.Seconds())})
	http.Redirect(w, r, "/", http.StatusFound)
}

type oidcClaims struct {
	Iss           string `json:"iss"`
	Sub           string `json:"sub"`
	Aud           any    `json:"aud"`
	Exp           int64  `json:"exp"`
	Nonce         string `json:"nonce"`
	Email         string `json:"email"`
	EmailVerified *bool  `json:"email_verified"`
	Name          string `json:"name"`
	PreferredName string `json:"preferred_username"`
}

func (s *Server) oidcExchange(r *http.Request, code, nonce, verifier string) (oidcClaims, error) {
	var c oidcClaims
	if code == "" {
		return c, errors.New("回调里没有授权码")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	d, err := s.oidc.discovery(ctx)
	if err != nil {
		return c, err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {s.oidcRedirectURL(r)}, "code_verifier": {verifier}, "client_id": {s.oidc.cfg.ClientID}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, d.Token, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if s.oidc.cfg.ClientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(s.oidc.cfg.ClientID), url.QueryEscape(s.oidc.cfg.ClientSecret))
	}
	resp, err := s.oidc.client.Do(req)
	if err != nil {
		return c, fmt.Errorf("换取令牌失败：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return c, fmt.Errorf("换取令牌失败：%d %s", resp.StatusCode, truncateRunes(string(body), 200))
	}
	var tok struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.IDToken == "" {
		return c, errors.New("身份提供方没有返回 id_token")
	}
	seg := strings.Split(tok.IDToken, ".")
	if len(seg) != 3 {
		return c, errors.New("id_token 格式不对")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg[1], "="))
	if err != nil || json.Unmarshal(payload, &c) != nil {
		return c, errors.New("id_token 解析失败")
	}
	switch {
	case strings.TrimRight(c.Iss, "/") != s.oidc.cfg.Issuer:
		return c, fmt.Errorf("id_token 签发方不对：%s", c.Iss)
	case !audHas(c.Aud, s.oidc.cfg.ClientID):
		return c, errors.New("id_token 不是签发给本平台的")
	case time.Now().Unix() > c.Exp+60:
		return c, errors.New("id_token 已过期")
	case c.Nonce != nonce:
		return c, errors.New("id_token nonce 不对")
	}
	// id_token 里没有邮箱时到用户信息端点取
	if c.Email == "" && d.UserInfo != "" && tok.AccessToken != "" {
		var ui oidcClaims
		if err := s.oidc.getJSON(ctx, d.UserInfo, tok.AccessToken, &ui); err == nil && ui.Sub == c.Sub {
			c.Email, c.EmailVerified = ui.Email, ui.EmailVerified
			if c.Name == "" {
				c.Name = ui.Name
			}
		}
	}
	if c.Name == "" {
		c.Name = c.PreferredName
	}
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	if c.Email == "" {
		return c, errors.New("身份提供方没有给出邮箱，请在 OIDC_SCOPES 里加上 email")
	}
	if c.EmailVerified != nil && !*c.EmailVerified {
		return c, errors.New("这个邮箱在身份提供方还没有验证")
	}
	if len(s.oidc.cfg.Domains) > 0 {
		dom := c.Email[strings.LastIndex(c.Email, "@")+1:]
		ok := false
		for _, d := range s.oidc.cfg.Domains {
			ok = ok || dom == d
		}
		if !ok {
			return c, fmt.Errorf("邮箱域名 %s 不允许登录", dom)
		}
	}
	return c, nil
}

func audHas(aud any, id string) bool {
	switch v := aud.(type) {
	case string:
		return v == id
	case []any:
		for _, x := range v {
			if x == id {
				return true
			}
		}
	}
	return false
}

// oidcFail 记审计并带着原因回到登录页。
func (s *Server) oidcFail(w http.ResponseWriter, r *http.Request, email string, err error) {
	s.App.Audit.Write(r.Context(), audit.Entry{Actor: email, Action: "auth.login", Result: "failed", Detail: "单点登录：" + err.Error(), IP: clientIP(r)})
	http.Redirect(w, r, "/?sso_error="+url.QueryEscape(err.Error()), http.StatusFound)
}
