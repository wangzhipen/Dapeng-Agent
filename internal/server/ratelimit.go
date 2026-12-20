package server

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/auth"
)

var trustProxy atomic.Bool

// llmRoutes 是会调用大模型（或者一次触发多次调用）的接口，单独用更严格的限额，防止一个账号把模型额度用光。
var llmRoutes = map[string]bool{
	"POST /api/chat":                         true,
	"POST /api/runs/{id}/confirm":            true,
	"POST /api/frameworks/{op}":              true,
	"POST /api/eval/run":                     true,
	"POST /api/eval/retrieval":               true,
	"POST /api/eval/chunking":                true,
	"POST /api/workflows/{id}/run":           true,
	"POST /api/tools/{name}/call":            true,
	"POST /api/tools/{name}/confirm-execute": true,
	"POST /api/kb/debug":                     true,
	"POST /api/admin/settings/model/test":    true,
}

// limiter 是按键（账号或 IP）的令牌桶：容量等于每分钟限额，按限额匀速补充，允许短时间的突发。
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	sweep   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter() *limiter { return &limiter{buckets: map[string]*bucket{}, sweep: time.Now()} }

// take 尝试取一个令牌；perMin<=0 表示不限。取不到时返回需要等待的时间。
func (l *limiter) take(key string, perMin int, now time.Time) (bool, time.Duration) {
	if perMin <= 0 {
		return true, 0
	}
	capacity := float64(perMin)
	rate := capacity / 60 // 每秒补充
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweep) > 5*time.Minute { // 清理长时间没用、已经补满的桶
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.sweep = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: capacity, last: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(capacity, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / rate * float64(time.Second))
	return false, wait
}

func tooMany(w http.ResponseWriter, wait time.Duration) {
	secs := int(math.Ceil(wait.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": fmt.Sprintf("请求太频繁，请 %d 秒后再试", secs), "code": "rate_limited"})
}

// allow 对已登录的调用做限流。系统令牌（AUTH_TOKEN）和带着正确服务令牌的框架服务回调不计入。
func (s *Server) allow(w http.ResponseWriter, r *http.Request, p auth.Principal) bool {
	if p.Via == "system" {
		return true
	}
	if tok := s.App.Cfg.PyServiceToken; tok != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Service-Token")), []byte(tok)) == 1 {
		return true
	}
	o := s.App.Cfg.Ops
	name, limit := "api", o.RateAPI
	if llmRoutes[r.Pattern] {
		name, limit = "llm", o.RateChat
	}
	ok, wait := s.lim.take(name+":"+p.User.ID, limit, time.Now())
	if !ok {
		s.mx.rateLimited(name)
		tooMany(w, wait)
	}
	return ok
}

// allowLogin 按 IP 限制登录尝试次数（账号本身还有连续失败锁定）。
func (s *Server) allowLogin(w http.ResponseWriter, ip string) bool {
	ok, wait := s.lim.take("login:"+ip, s.App.Cfg.Ops.RateLogin, time.Now())
	if !ok {
		s.mx.rateLimited("login")
		tooMany(w, wait)
	}
	return ok
}
