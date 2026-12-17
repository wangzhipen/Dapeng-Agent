package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/dop251/goja"

	"github.com/wangzhipen/Dapeng-Agent/internal/tools"
)

const (
	maxLoopItems     = 200
	defaultLoopItems = 50
	maxHTTPBody      = 1 << 20 // http 节点最多读 1 MB 响应
	codeTimeout      = 2 * time.Second
)

// ---- http 节点 ----

// newHTTPClient 返回 http 节点用的客户端：禁止访问链路本地地址（云主机元数据服务就在这里），最多跟随 3 次跳转。
func newHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
				return fmt.Errorf("不允许访问地址 %s", host)
			}
			return nil
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = dialer.DialContext
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("跳转次数过多")
			}
			return nil
		},
	}
}

type httpCall struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body,omitempty"`
}

// prepareHTTP 渲染 http 节点的请求。请求头里的值在输入记录里会被打码。
func (e *Engine) prepareHTTP(step Step, run *Run) (httpCall, error) {
	c := httpCall{Method: strings.ToUpper(strings.TrimSpace(step.Method)), URL: strings.TrimSpace(asString(e.resolve(step.URL, run)))}
	if c.Method == "" {
		c.Method = "GET"
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return c, fmt.Errorf("地址 %q 不是合法的 http(s) 地址", c.URL)
	}
	if len(step.Headers) > 0 {
		c.Headers = map[string]string{}
		for k, v := range step.Headers {
			c.Headers[k] = asString(e.resolve(v, run))
		}
	}
	if step.Body != nil {
		c.Body = e.resolveAny(step.Body, run)
	}
	return c, nil
}

// maskedHeaders 返回打码后的请求头，用于运行记录：鉴权信息不落盘。
func (c httpCall) masked() httpCall {
	out := c
	if len(c.Headers) > 0 {
		out.Headers = map[string]string{}
		for k, v := range c.Headers {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "auth") || strings.Contains(lk, "token") || strings.Contains(lk, "key") || strings.Contains(lk, "secret") || strings.Contains(lk, "cookie") {
				v = "******"
			}
			out.Headers[k] = v
		}
	}
	return out
}

func (e *Engine) doHTTP(ctx context.Context, step Step, c httpCall) (any, error) {
	timeout := time.Duration(step.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	ctype := ""
	switch b := c.Body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
		ctype = "text/plain; charset=utf-8"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
		ctype = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, c.URL, body)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("User-Agent", "Dapeng-Agent-Workflow/1.0")
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	client := e.HTTP
	if client == nil {
		client = newHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody+1))
	if err != nil {
		return nil, err
	}
	truncated := len(raw) > maxHTTPBody
	if truncated {
		raw = raw[:maxHTTPBody]
	}
	var parsed any = string(raw)
	if json.Valid(raw) {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			parsed = v
		}
	}
	out := map[string]any{"status": resp.StatusCode, "ok": resp.StatusCode < 400, "body": parsed}
	if truncated {
		out["truncated"] = true
	}
	if resp.StatusCode >= 400 {
		return out, fmt.Errorf("对方返回 %d：%s", resp.StatusCode, truncate(string(raw), 200))
	}
	return out, nil
}

func (e *Engine) runHTTP(ctx context.Context, d Definition, run *Run, step Step, approved bool) {
	start := time.Now()
	res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, StartedAt: start.UTC()}
	c, err := e.prepareHTTP(step, run)
	res.Input = c.masked()
	if err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	if httpWrites(c.Method) && !approved {
		msg := fmt.Sprintf("步骤「%s」将向外部系统发送 %s %s", firstNonEmpty(step.Name, step.ID), c.Method, c.URL)
		if c.Body != nil {
			b, _ := json.Marshal(c.Body)
			msg += "：" + truncate(string(b), 300)
		}
		res.Status = "waiting_approval"
		e.wait(run, res, msg)
		return
	}
	out, err := e.doHTTP(ctx, step, c)
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		if out != nil {
			res.Output = out
		}
		e.stepFailed(d, run, step, res, err)
		return
	}
	e.stepDone(d, run, step, res, out)
}

// ---- code 节点 ----

func compileCode(code string) error {
	_, err := goja.Compile("step.js", wrapCode(code), true)
	return err
}

// wrapCode 把用户代码包成函数：代码里用 return 返回结果。
func wrapCode(code string) string {
	return "(function(){\n" + code + "\n})()"
}

// codeEnv 是代码里能读到的变量：inputs、steps，以及循环里的 item、index。
func (e *Engine) codeEnv(run *Run) map[string]any {
	env := map[string]any{"inputs": normalizeJSON(run.Inputs), "steps": normalizeJSON(run.outputs)}
	for k, v := range run.scope {
		env[k] = v
	}
	return env
}

// runCode 在沙箱里运行 JavaScript：没有文件、网络和模块，超过 2 秒自动中断。
func runCode(ctx context.Context, code string, env map[string]any) (any, error) {
	prog, err := goja.Compile("step.js", wrapCode(code), true)
	if err != nil {
		return nil, fmt.Errorf("代码有语法错误：%w", err)
	}
	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	for k, v := range env {
		if err := vm.Set(k, v); err != nil {
			return nil, err
		}
	}
	var logs []string
	console := vm.NewObject()
	_ = console.Set("log", func(call goja.FunctionCall) goja.Value {
		parts := make([]string, len(call.Arguments))
		for i, a := range call.Arguments {
			parts[i] = a.String()
		}
		if len(logs) < 50 {
			logs = append(logs, strings.Join(parts, " "))
		}
		return goja.Undefined()
	})
	_ = vm.Set("console", console)
	cctx, cancel := context.WithTimeout(ctx, codeTimeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		select {
		case <-cctx.Done():
			vm.Interrupt("运行超时（超过 2 秒）")
		case <-done:
		}
	}()
	v, err := vm.RunProgram(prog)
	close(done)
	if err != nil {
		var ie *goja.InterruptedError
		if errors.As(err, &ie) {
			return nil, errors.New("代码运行超时（超过 2 秒）或被取消")
		}
		return nil, fmt.Errorf("代码运行出错：%w", err)
	}
	var out any
	if v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
		out = normalizeJSON(v.Export())
	}
	if len(logs) > 0 {
		return map[string]any{"result": out, "logs": logs}, nil
	}
	return out, nil
}

// ---- loop 节点 ----

func toList(v any) ([]any, error) {
	switch x := v.(type) {
	case []any:
		return x, nil
	case nil:
		return nil, nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil, nil
		}
		var arr []any
		if strings.HasPrefix(s, "[") && json.Unmarshal([]byte(s), &arr) == nil {
			return arr, nil
		}
		// 多行文本按行遍历
		var out []any
		for _, line := range strings.Split(s, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
		return out, nil
	case map[string]any:
		for _, k := range []string{"items", "list", "data", "rows", "hits"} {
			if arr, ok := x[k].([]any); ok {
				return arr, nil
			}
		}
	}
	norm := normalizeJSON(v)
	if arr, ok := norm.([]any); ok {
		return arr, nil
	}
	return nil, fmt.Errorf("items 的值不是列表（实际是 %T）", v)
}

func (e *Engine) runLoop(ctx context.Context, d Definition, run *Run, step Step) {
	start := time.Now()
	res := StepResult{ID: step.ID, Name: step.Name, Type: step.Type, StartedAt: start.UTC()}
	items, err := toList(e.resolve(step.Items, run))
	if err != nil {
		e.stepFailed(d, run, step, res, err)
		return
	}
	limit := step.MaxItems
	if limit <= 0 {
		limit = defaultLoopItems
	}
	skipped := 0
	if len(items) > limit {
		skipped = len(items) - limit
		items = items[:limit]
	}
	res.Input = map[string]any{"count": len(items), "skipped": skipped}
	body := *step.Do
	if body.ID == "" {
		body.ID = step.ID + "_do"
	}
	results := make([]any, 0, len(items))
	failures := 0
	var firstErr error
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			firstErr = err
			break
		}
		run.scope = map[string]any{"item": item, "index": i}
		out, err := e.runOne(ctx, run, body)
		if err != nil {
			failures++
			if firstErr == nil {
				firstErr = fmt.Errorf("第 %d 项：%w", i+1, err)
			}
			results = append(results, map[string]any{"error": err.Error()})
			if !body.ContinueOnError {
				break
			}
			continue
		}
		results = append(results, out)
	}
	run.scope = nil
	res.DurationMS = time.Since(start).Milliseconds()
	out := map[string]any{"items": results, "count": len(results), "failed": failures}
	if skipped > 0 {
		out["skipped"] = skipped
	}
	if firstErr != nil && (!body.ContinueOnError || failures == len(items)) {
		res.Output = normalizeJSON(out)
		e.stepFailed(d, run, step, res, firstErr)
		return
	}
	e.stepDone(d, run, step, res, normalizeJSON(out))
}

// runOne 运行一个不会跳转、不会等待审批的步骤，返回输出（循环体和单步调试用）。
func (e *Engine) runOne(ctx context.Context, run *Run, step Step) (any, error) {
	switch step.Type {
	case "tool":
		tool, ok := e.Tools.Get(step.Tool)
		if !ok {
			return nil, fmt.Errorf("工具 %s 不存在", step.Tool)
		}
		if tool.Risk.NeedsConfirm() && !step.AutoApprove {
			return nil, fmt.Errorf("工具 %s 会修改数据，循环里不能逐项等审批，请设置 auto_approve", step.Tool)
		}
		args, _ := e.resolveAny(step.Args, run).(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		raw, _ := json.Marshal(args)
		if _, err := tools.ParseArgs(tool, string(raw)); err != nil {
			return nil, err
		}
		out, err := tool.Run(ctx, args)
		return normalizeJSON(out), err
	case "http":
		c, err := e.prepareHTTP(step, run)
		if err != nil {
			return nil, err
		}
		if httpWrites(c.Method) && !step.AutoApprove {
			return nil, errors.New("会修改数据的请求在循环里不能逐项等审批，请设置 auto_approve")
		}
		return e.doHTTP(ctx, step, c)
	}
	_, out, err := e.execSimple(ctx, run, step)
	return out, err
}
