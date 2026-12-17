package server

import (
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/trace"
)

// metrics 收集 Prometheus 格式的监控指标。标签只用路由模板、方法、状态码这类有限取值，不会因为请求内容无限增长。
type metrics struct {
	start    time.Time
	inFlight atomic.Int64

	mu       sync.Mutex
	requests map[[3]string]float64 // method, route, code
	latency  map[string]*histogram // route
	limited  map[string]float64    // bucket
	runs     map[[2]string]float64 // kind, status
	tokens   map[string]float64    // kind
	runDur   map[string]*histogram // kind
	tools    map[[2]string]float64 // tool, result
}

var httpBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
var runBuckets = []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300}

type histogram struct {
	counts []float64
	sum    float64
	n      float64
}

func (h *histogram) observe(buckets []float64, v float64) {
	if h.counts == nil {
		h.counts = make([]float64, len(buckets))
	}
	for i, b := range buckets {
		if v <= b {
			h.counts[i]++
		}
	}
	h.sum += v
	h.n++
}

func newMetrics() *metrics {
	m := &metrics{
		start:    time.Now(),
		requests: map[[3]string]float64{},
		latency:  map[string]*histogram{},
		limited:  map[string]float64{},
		runs:     map[[2]string]float64{},
		tokens:   map[string]float64{},
		runDur:   map[string]*histogram{},
		tools:    map[[2]string]float64{},
	}
	trace.SetObserver(m.observeRun)
	return m
}

// routeOf 取路由模板（如 /api/kb/docs/{id}），不在路由表里的请求统一记为 unmatched。
func routeOf(r *http.Request) string {
	p := r.Pattern
	if i := strings.IndexByte(p, ' '); i >= 0 {
		p = p[i+1:]
	}
	if p == "" {
		return "unmatched"
	}
	return p
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware 统计请求数、耗时和进行中的请求。
func (m *metrics) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		m.inFlight.Add(1)
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			m.inFlight.Add(-1)
			code := sw.code
			if code == 0 {
				code = http.StatusOK
			}
			route := routeOf(r)
			m.mu.Lock()
			m.requests[[3]string{r.Method, route, strconv.Itoa(code)}]++
			h := m.latency[route]
			if h == nil {
				h = &histogram{}
				m.latency[route] = h
			}
			h.observe(httpBuckets, time.Since(start).Seconds())
			m.mu.Unlock()
		}()
		next.ServeHTTP(sw, r)
	})
}

func (m *metrics) rateLimited(bucket string) {
	m.mu.Lock()
	m.limited[bucket]++
	m.mu.Unlock()
}

// observeRun 在一次对话、工作流或评测运行结束时被调用。
func (m *metrics) observeRun(r trace.Record) {
	kind := r.Kind
	if kind == "" {
		kind = "chat"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[[2]string{kind, r.Status}]++
	m.tokens[kind] += float64(r.Tokens)
	h := m.runDur[kind]
	if h == nil {
		h = &histogram{}
		m.runDur[kind] = h
	}
	h.observe(runBuckets, float64(r.DurationMS)/1000)
	for _, st := range r.Steps {
		if st.Type != "tool" {
			continue
		}
		res := "ok"
		if st.Error != "" {
			res = "error"
		}
		m.tools[[2]string{st.Name, res}]++
	}
}

func esc(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func sortedKeys[K comparable, V any](m map[K]V, less func(a, b K) bool) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	return keys
}

func less3(a, b [3]string) bool {
	return a[0]+"\x00"+a[1]+"\x00"+a[2] < b[0]+"\x00"+b[1]+"\x00"+b[2]
}
func less2(a, b [2]string) bool { return a[0]+"\x00"+a[1] < b[0]+"\x00"+b[1] }
func less1(a, b string) bool    { return a < b }

func writeHist(w io.Writer, name, label, value string, buckets []float64, h *histogram) {
	for i, b := range buckets {
		fmt.Fprintf(w, "%s_bucket{%s=\"%s\",le=\"%g\"} %g\n", name, label, esc(value), b, h.counts[i])
	}
	fmt.Fprintf(w, "%s_bucket{%s=\"%s\",le=\"+Inf\"} %g\n", name, label, esc(value), h.n)
	fmt.Fprintf(w, "%s_sum{%s=\"%s\"} %g\n", name, label, esc(value), h.sum)
	fmt.Fprintf(w, "%s_count{%s=\"%s\"} %g\n", name, label, esc(value), h.n)
}

// handleMetrics 输出 Prometheus 文本格式。需要 METRICS_TOKEN（没设置时用 AUTH_TOKEN）。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	tok := s.App.MetricsToken()
	if tok == "" {
		writeErr(w, http.StatusNotFound, fmt.Errorf("没有开放 /metrics：设置 METRICS_TOKEN 后可用"))
		return
	}
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("需要 Authorization: Bearer <METRICS_TOKEN>"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	m := s.mx
	dbUp := 1
	if err := s.App.Ready(r.Context()); err != nil {
		dbUp = 0
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	ops := s.App.Ops(r.Context())

	fmt.Fprintf(w, "# HELP dapeng_build_info 版本信息\n# TYPE dapeng_build_info gauge\ndapeng_build_info{version=\"%s\",go=\"%s\"} 1\n", esc(app.Version), runtime.Version())
	fmt.Fprintf(w, "# HELP dapeng_up 服务在运行\n# TYPE dapeng_up gauge\ndapeng_up 1\n")
	fmt.Fprintf(w, "# HELP dapeng_db_up 数据库能连上为 1（本地文件模式恒为 1）\n# TYPE dapeng_db_up gauge\ndapeng_db_up %d\n", dbUp)
	fmt.Fprintf(w, "# HELP dapeng_uptime_seconds 启动以来的秒数\n# TYPE dapeng_uptime_seconds gauge\ndapeng_uptime_seconds %g\n", time.Since(m.start).Seconds())
	fmt.Fprintf(w, "# HELP dapeng_http_in_flight 正在处理的请求数\n# TYPE dapeng_http_in_flight gauge\ndapeng_http_in_flight %d\n", m.inFlight.Load())
	fmt.Fprintf(w, "# HELP go_goroutines 协程数\n# TYPE go_goroutines gauge\ngo_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintf(w, "# HELP go_memstats_heap_alloc_bytes 堆内存\n# TYPE go_memstats_heap_alloc_bytes gauge\ngo_memstats_heap_alloc_bytes %d\n", ms.HeapAlloc)
	if lb := ops.LastBackup; lb != nil {
		ok := 0
		if lb.OK {
			ok = 1
		}
		fmt.Fprintf(w, "# HELP dapeng_backup_last_ok 最近一次备份是否成功\n# TYPE dapeng_backup_last_ok gauge\ndapeng_backup_last_ok %d\n", ok)
		fmt.Fprintf(w, "# HELP dapeng_backup_last_timestamp_seconds 最近一次备份的时间\n# TYPE dapeng_backup_last_timestamp_seconds gauge\ndapeng_backup_last_timestamp_seconds %d\n", lb.At.Unix())
	}
	if len(ops.Backups) > 0 {
		fmt.Fprintf(w, "# HELP dapeng_backup_newest_timestamp_seconds 备份目录里最新备份文件的时间\n# TYPE dapeng_backup_newest_timestamp_seconds gauge\ndapeng_backup_newest_timestamp_seconds %d\n", ops.Backups[0].CreatedAt.Unix())
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprintf(w, "# HELP dapeng_http_requests_total HTTP 请求数\n# TYPE dapeng_http_requests_total counter\n")
	for _, k := range sortedKeys(m.requests, less3) {
		fmt.Fprintf(w, "dapeng_http_requests_total{method=\"%s\",route=\"%s\",code=\"%s\"} %g\n", esc(k[0]), esc(k[1]), k[2], m.requests[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_http_request_duration_seconds HTTP 请求耗时（流式对话按整个回答计算）\n# TYPE dapeng_http_request_duration_seconds histogram\n")
	for _, k := range sortedKeys(m.latency, less1) {
		writeHist(w, "dapeng_http_request_duration_seconds", "route", k, httpBuckets, m.latency[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_rate_limited_total 被限流拒绝的请求数\n# TYPE dapeng_rate_limited_total counter\n")
	for _, k := range sortedKeys(m.limited, less1) {
		fmt.Fprintf(w, "dapeng_rate_limited_total{bucket=\"%s\"} %g\n", esc(k), m.limited[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_runs_total 智能体对话、工作流、评测运行次数\n# TYPE dapeng_runs_total counter\n")
	for _, k := range sortedKeys(m.runs, less2) {
		fmt.Fprintf(w, "dapeng_runs_total{kind=\"%s\",status=\"%s\"} %g\n", esc(k[0]), esc(k[1]), m.runs[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_llm_tokens_total 大模型消耗的 token 数\n# TYPE dapeng_llm_tokens_total counter\n")
	for _, k := range sortedKeys(m.tokens, less1) {
		fmt.Fprintf(w, "dapeng_llm_tokens_total{kind=\"%s\"} %g\n", esc(k), m.tokens[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_run_duration_seconds 一次运行的耗时\n# TYPE dapeng_run_duration_seconds histogram\n")
	for _, k := range sortedKeys(m.runDur, less1) {
		writeHist(w, "dapeng_run_duration_seconds", "kind", k, runBuckets, m.runDur[k])
	}
	fmt.Fprintf(w, "# HELP dapeng_tool_calls_total 工具调用次数\n# TYPE dapeng_tool_calls_total counter\n")
	for _, k := range sortedKeys(m.tools, less2) {
		fmt.Fprintf(w, "dapeng_tool_calls_total{tool=\"%s\",result=\"%s\"} %g\n", esc(k[0]), k[1], m.tools[k])
	}
}

// readyz 在数据库连得上时返回 200，否则 503，给负载均衡和编排系统判断是否把流量切过来。
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if err := s.App.Ready(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "数据库连接失败"})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ready", "version": app.Version})
}
