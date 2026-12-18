package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/audit"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// fakeIdP 是一个最小的 OIDC 身份提供方：用户访问授权地址时直接“登录成功”跳回。
type fakeIdP struct {
	*httptest.Server
	mu        sync.Mutex
	email     string
	verified  bool
	challenge map[string]string // code -> code_challenge
	nonce     map[string]string // code -> nonce
	aud       string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	f := &fakeIdP{verified: true, challenge: map[string]string{}, nonce: map[string]string{}, aud: "dapeng"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token"})
		case "/authorize":
			q := r.URL.Query()
			if q.Get("client_id") != "dapeng" || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
				http.Error(w, "bad authorize request", 400)
				return
			}
			code := "code-" + q.Get("state")
			f.mu.Lock()
			f.challenge[code], f.nonce[code] = q.Get("code_challenge"), q.Get("nonce")
			f.mu.Unlock()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
		case "/token":
			id, secret, _ := r.BasicAuth()
			_ = r.ParseForm()
			code := r.PostForm.Get("code")
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			f.mu.Lock()
			ch, nonce := f.challenge[code], f.nonce[code]
			delete(f.challenge, code) // 授权码只能用一次
			email, verified, aud := f.email, f.verified, f.aud
			f.mu.Unlock()
			if id != "dapeng" || secret != "s3cret" || ch == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != ch {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			claims, _ := json.Marshal(map[string]any{"iss": f.URL, "sub": "u-1", "aud": []string{aud}, "exp": time.Now().Add(time.Minute).Unix(), "nonce": nonce,
				"email": email, "email_verified": verified, "name": "单点用户"})
			jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": jwt, "access_token": "at", "token_type": "Bearer"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestOIDCLogin(t *testing.T) {
	idp := newFakeIdP(t)
	t.Setenv("OIDC_ISSUER", idp.URL)
	t.Setenv("OIDC_CLIENT_ID", "dapeng")
	t.Setenv("OIDC_CLIENT_SECRET", "s3cret")
	t.Setenv("OIDC_NAME", "公司 SSO")
	t.Setenv("OIDC_ALLOWED_DOMAINS", "corp.test")
	ts, a := newAccountServer(t)

	var opts struct {
		OIDC *struct{ Name string } `json:"oidc"`
	}
	newBrowser(t, ts).must("GET", "/api/auth/options", "", 200, &opts)
	if opts.OIDC == nil || opts.OIDC.Name != "公司 SSO" {
		t.Fatalf("登录页应能看到单点登录：%+v", opts)
	}

	// sso 登录一圈，返回最后落到的地址
	login := func(b *browser) string {
		t.Helper()
		var last *url.URL
		b.c.CheckRedirect = func(r *http.Request, via []*http.Request) error { last = r.URL; return nil }
		resp, err := b.c.Get(ts.URL + "/api/auth/oidc/start")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return last.String()
	}
	setIdP := func(email string, verified bool) {
		idp.mu.Lock()
		idp.email, idp.verified = email, verified
		idp.mu.Unlock()
	}

	// 默认不自动建账号：没有账号的人进不来，并说明原因
	setIdP("new@corp.test", true)
	b := newBrowser(t, ts)
	if to := login(b); !strings.Contains(to, "sso_error=") || !strings.Contains(to, url.QueryEscape("还没有平台账号")) {
		t.Fatalf("没有账号应回到登录页并说明：%s", to)
	}
	b.must("GET", "/api/me", "", 401, nil)

	// 已有账号（同邮箱）可以直接登录
	setIdP("ROOT@corp.test", true)
	b = newBrowser(t, ts)
	if to := login(b); strings.Contains(to, "sso_error") {
		t.Fatalf("已有账号应登录成功：%s", to)
	}
	var me struct {
		User struct{ Email string } `json:"user"`
	}
	b.must("GET", "/api/me", "", 200, &me)
	if me.User.Email != "root@corp.test" {
		t.Fatalf("应登录为 root：%+v", me)
	}

	// 邮箱没验证、域名不允许：拒绝
	setIdP("root@corp.test", false)
	if to := login(newBrowser(t, ts)); !strings.Contains(to, "sso_error=") {
		t.Fatalf("邮箱没验证应拒绝：%s", to)
	}
	setIdP("someone@evil.test", true)
	if to := login(newBrowser(t, ts)); !strings.Contains(to, url.QueryEscape("不允许登录")) {
		t.Fatalf("域名不允许应拒绝：%s", to)
	}

	// 签发给别的应用的 id_token 不能用
	setIdP("root@corp.test", true)
	idp.mu.Lock()
	idp.aud = "other-app"
	idp.mu.Unlock()
	if to := login(newBrowser(t, ts)); !strings.Contains(to, "sso_error=") {
		t.Fatalf("aud 不对应拒绝：%s", to)
	}
	idp.mu.Lock()
	idp.aud = "dapeng"
	idp.mu.Unlock()

	// 伪造回调（没有 state Cookie）不能登录
	nb := newBrowser(t, ts)
	resp, err := nb.c.Get(ts.URL + "/api/auth/oidc/callback?code=x&state=y")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	nb.must("GET", "/api/me", "", 401, nil)

	// 失败的单点登录也记审计
	es, _ := a.Audit.List(t.Context(), auditQuery("auth.login", "failed"))
	if len(es) < 4 {
		t.Fatalf("失败的单点登录应记审计：%d", len(es))
	}
}

func TestOIDCAutoCreate(t *testing.T) {
	idp := newFakeIdP(t)
	t.Setenv("OIDC_ISSUER", idp.URL)
	t.Setenv("OIDC_CLIENT_ID", "dapeng")
	t.Setenv("OIDC_CLIENT_SECRET", "s3cret")
	t.Setenv("OIDC_AUTO_CREATE", "true")
	t.Setenv("OIDC_DEFAULT_ROLE", "member")
	ts, a := newAccountServer(t)
	idp.email = "zhang@corp.test"
	b := newBrowser(t, ts)
	resp, err := b.c.Get(ts.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var me struct {
		User struct {
			Email, Name        string
			MustChangePassword bool `json:"mustChangePassword"`
		} `json:"user"`
		Workspaces []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"workspaces"`
	}
	b.must("GET", "/api/me", "", 200, &me)
	if me.User.Email != "zhang@corp.test" || me.User.Name != "单点用户" || me.User.MustChangePassword {
		t.Fatalf("应自动建账号：%+v", me.User)
	}
	if len(me.Workspaces) != 1 || me.Workspaces[0].ID != "default" || me.Workspaces[0].Role != "member" {
		t.Fatalf("应加入默认空间并给 member：%+v", me.Workspaces)
	}
	if u, ok := a.Auth.UserByEmail("zhang@corp.test"); !ok || u.ID == "" {
		t.Fatal("账号应已保存")
	}
}

func auditQuery(action, result string) audit.Query {
	return audit.Query{Workspace: store.Global, Action: action, Result: result, Limit: 100}
}
