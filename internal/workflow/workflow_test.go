package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/prompt"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func newTestEngine(t *testing.T, builtin ...Definition) *Engine {
	t.Helper()
	defs := map[string]Definition{}
	for _, d := range builtin {
		defs[d.ID] = d
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(defs, store.Of(fs, "workflow_run", "ws"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.AttachStore(context.Background(), store.Of(fs, "workflow_def", "ws"), store.Of(fs, "workflow_def_version", "ws"), store.Of(fs, "workflow_hook", "ws")); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestBuiltinDefinitionsStillValid(t *testing.T) {
	defs, err := LoadDefinitions(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) == 0 {
		t.Fatal("应能读到内置流程")
	}
}

func TestValidateNewNodes(t *testing.T) {
	ok := Definition{ID: "demo", Steps: []Step{
		{ID: "s", Type: "set", Vars: map[string]any{"a": "1"}},
		{ID: "c", Type: "code", Code: "return 1"},
		{ID: "h", Type: "http", URL: "https://example.com", Method: "get"},
		{ID: "l", Type: "loop", Items: "{{steps.s.list}}", Do: &Step{Type: "code", Code: "return item"}},
		{ID: "e", Type: "end"},
	}}
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]Definition{
		"坏的流程 id":    {ID: "Bad ID", Steps: []Step{{ID: "a", Type: "end"}}},
		"步骤叫 end":    {ID: "demo", Steps: []Step{{ID: "end", Type: "end"}}},
		"代码语法错":      {ID: "demo", Steps: []Step{{ID: "c", Type: "code", Code: "return ("}}},
		"set 没变量":    {ID: "demo", Steps: []Step{{ID: "s", Type: "set"}}},
		"http 没地址":   {ID: "demo", Steps: []Step{{ID: "h", Type: "http"}}},
		"http 方法不对":  {ID: "demo", Steps: []Step{{ID: "h", Type: "http", URL: "http://x", Method: "TRACE"}}},
		"循环没 do":     {ID: "demo", Steps: []Step{{ID: "l", Type: "loop", Items: "x"}}},
		"循环体嵌套":      {ID: "demo", Steps: []Step{{ID: "l", Type: "loop", Items: "x", Do: &Step{Type: "loop", Items: "y", Do: &Step{Type: "set"}}}}},
		"循环体写操作没自动批": {ID: "demo", Steps: []Step{{ID: "l", Type: "loop", Items: "x", Do: &Step{Type: "http", URL: "http://x", Method: "POST"}}}},
		"重复输入名":      {ID: "demo", Inputs: []Input{{Name: "a"}, {Name: "a"}}, Steps: []Step{{ID: "a", Type: "end"}}},
		"跳到不存在":      {ID: "demo", Steps: []Step{{ID: "a", Type: "set", Vars: map[string]any{"x": 1}, Next: "zz"}}},
	}
	for name, d := range cases {
		if err := Validate(d); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s：应校验失败，得到 %v", name, err)
		}
	}
}

func TestSetCodeLoopEnd(t *testing.T) {
	d := Definition{ID: "calc", Inputs: []Input{{Name: "names", Default: "张三\n李四\n王五"}}, Steps: []Step{
		{ID: "vars", Type: "set", Vars: map[string]any{"greeting": "你好", "who": "{{inputs.names}}"}},
		{ID: "split", Type: "code", Code: "return { list: inputs.names.split('\\n'), total: inputs.names.split('\\n').length }"},
		{ID: "each", Type: "loop", Items: "{{steps.split.list}}", Do: &Step{Type: "code", Code: "return steps.vars.greeting + '，' + item + '（' + (index + 1) + '）'"}},
		{ID: "check", Type: "condition", If: "{{steps.split.total}} > 2", Then: "done", Else: "small"},
		{ID: "small", Type: "end", Output: "太少"},
		{ID: "done", Type: "end", Output: "{{steps.each.items}}"},
	}}
	e := newTestEngine(t)
	run, err := e.TestRun(context.Background(), d, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" {
		t.Fatalf("状态 %s：%s", run.Status, run.Error)
	}
	out, _ := json.Marshal(run.Output)
	if !strings.Contains(string(out), "你好，李四（2）") || strings.Contains(string(out), "太少") {
		t.Fatalf("输出不对：%s", out)
	}
	if !run.Test || run.Definition == nil {
		t.Fatal("试运行应保存草稿")
	}
}

func TestCodeSandbox(t *testing.T) {
	if _, err := runCode(context.Background(), "while(true){}", nil); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("死循环应被中断：%v", err)
	}
	if _, err := runCode(context.Background(), "return require('fs')", nil); err == nil {
		t.Fatal("代码里不应有 require")
	}
	out, err := runCode(context.Background(), "console.log('hi', 1); return 2", nil)
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if asString(m["result"]) != "2" || !strings.Contains(asString(m["logs"]), "hi 1") {
		t.Fatalf("输出 %v", out)
	}
}

func TestHTTPNodeAndApproval(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b)+" "+r.Header.Get("X-Key"))
		if r.URL.Path == "/fail" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`{"orders":[{"id":1},{"id":2}]}`))
	}))
	defer srv.Close()
	d := Definition{ID: "api", Steps: []Step{
		{ID: "list", Type: "http", URL: srv.URL + "/orders?q={{inputs.q}}", Headers: map[string]string{"X-Key": "secret-1"}},
		{ID: "push", Type: "http", Method: "POST", URL: srv.URL + "/notify", Body: map[string]any{"count": "{{steps.list.body.orders}}"}},
		{ID: "fin", Type: "end", Output: "{{steps.push.status}}"},
	}}
	e := newTestEngine(t)
	run, err := e.TestRun(context.Background(), d, map[string]string{"q": "a"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "waiting_approval" || len(got) != 1 {
		t.Fatalf("POST 应等审批：%s %v", run.Status, got)
	}
	in, _ := json.Marshal(run.Steps[0].Input)
	if strings.Contains(string(in), "secret-1") {
		t.Fatalf("运行记录里不应有鉴权头：%s", in)
	}
	run, err = e.Approve(context.Background(), run.ID, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" || len(got) != 2 || !strings.Contains(got[1], `"count":[{"id":1},{"id":2}]`) {
		t.Fatalf("审批后应发送：%s %s %v", run.Status, run.Error, got)
	}
	if asString(run.Output) != "200" {
		t.Fatalf("输出 %v", run.Output)
	}

	bad := Definition{ID: "bad", Steps: []Step{{ID: "x", Type: "http", URL: srv.URL + "/fail"}}}
	run, _ = e.TestRun(context.Background(), bad, nil, "test")
	if run.Status != "failed" || !strings.Contains(run.Error, "500") {
		t.Fatalf("500 应失败：%s %s", run.Status, run.Error)
	}
	meta := Definition{ID: "meta", Steps: []Step{{ID: "x", Type: "http", URL: "http://169.254.169.254/latest/meta-data"}}}
	run, _ = e.TestRun(context.Background(), meta, nil, "test")
	if run.Status != "failed" || !strings.Contains(run.Error, "不允许") {
		t.Fatalf("元数据地址应被拦截：%s %s", run.Status, run.Error)
	}
}

func TestSaveVersionsRestoreDelete(t *testing.T) {
	builtin := Definition{ID: "daily", Name: "日报", Steps: []Step{{ID: "a", Type: "end"}}}
	e := newTestEngine(t, builtin)
	ctx := context.Background()
	if _, err := e.Delete(ctx, "daily"); !errors.Is(err, ErrBuiltin) {
		t.Fatalf("没改过的内置流程不能删：%v", err)
	}
	d := Definition{ID: "mine", Name: "我的", Steps: []Step{{ID: "a", Type: "set", Vars: map[string]any{"v": 1}}}}
	v1, err := e.Save(ctx, d, "u", 0, true)
	if err != nil || v1.Version != 1 {
		t.Fatalf("新建 %v %v", v1.Version, err)
	}
	if _, err := e.Save(ctx, d, "u", 0, true); !errors.Is(err, ErrExists) {
		t.Fatalf("重复新建应报错：%v", err)
	}
	d.Steps[0].Vars = map[string]any{"v": 2}
	v2, err := e.Save(ctx, d, "u", 1, false)
	if err != nil || v2.Version != 2 {
		t.Fatalf("修改 %v %v", v2.Version, err)
	}
	if _, err := e.Save(ctx, d, "u", 1, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("基于旧版本保存应冲突：%v", err)
	}
	vs, _ := e.Versions(ctx, "mine")
	if len(vs) != 2 || vs[0].Version != 2 {
		t.Fatalf("版本列表 %v", vs)
	}
	r, err := e.Restore(ctx, "mine", 1, "u")
	if err != nil || r.Version != 3 || r.Steps[0].Vars["v"].(float64) != 1 {
		t.Fatalf("恢复 %+v %v", r, err)
	}

	// 改写内置流程，删掉后恢复成内置
	b := builtin
	b.Name = "日报（改）"
	if _, err := e.Save(ctx, b, "u", 0, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Def("daily"); got.Name != "日报（改）" || !got.Customized {
		t.Fatalf("改写 %+v", got)
	}
	restored, err := e.Delete(ctx, "daily")
	if err != nil || !restored {
		t.Fatalf("删除改写 %v %v", restored, err)
	}
	if got, _ := e.Def("daily"); got.Name != "日报" || !got.Builtin {
		t.Fatalf("应恢复成内置 %+v", got)
	}

	// 重启后从存储里读回来
	if _, err := e.Delete(ctx, "mine"); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Def("mine"); ok {
		t.Fatal("删除后不应还在")
	}
}

func TestReloadFromStore(t *testing.T) {
	fs, _ := store.NewFileStore(t.TempDir())
	cols := func(e *Engine) {
		if err := e.AttachStore(context.Background(), store.Of(fs, "workflow_def", "w"), store.Of(fs, "workflow_def_version", "w"), store.Of(fs, "workflow_hook", "w")); err != nil {
			t.Fatal(err)
		}
	}
	e1, _ := NewEngine(nil, store.Of(fs, "workflow_run", "w"))
	cols(e1)
	if _, err := e1.Save(context.Background(), Definition{ID: "keep", Steps: []Step{{ID: "a", Type: "end"}}, Schedule: "@daily 09:00"}, "u", 0, true); err != nil {
		t.Fatal(err)
	}
	token, err := e1.EnableWebhook(context.Background(), "keep", "u")
	if err != nil {
		t.Fatal(err)
	}
	e2, _ := NewEngine(nil, store.Of(fs, "workflow_run", "w"))
	cols(e2)
	d, ok := e2.Def("keep")
	if !ok || d.Schedule != "@daily 09:00" || !d.Webhook {
		t.Fatalf("重启后应读回 %+v", d)
	}
	if !e2.CheckWebhook("keep", token) || e2.CheckWebhook("keep", token+"x") || e2.CheckWebhook("other", token) {
		t.Fatal("Webhook 令牌校验不对")
	}
	if err := e2.DisableWebhook(context.Background(), "keep"); err != nil || e2.CheckWebhook("keep", token) {
		t.Fatal("关闭后令牌应失效")
	}
}

func TestDebugStep(t *testing.T) {
	e := newTestEngine(t)
	d := Definition{ID: "dbg", Inputs: []Input{{Name: "n", Default: "3"}}, Steps: []Step{
		{ID: "cond", Type: "condition", If: "{{steps.prev.score}} >= {{inputs.n}}", Then: "yes", Else: "no"},
		{ID: "yes", Type: "code", Code: "return steps.prev.score * 2"},
		{ID: "no", Type: "http", Method: "DELETE", URL: "http://127.0.0.1:1/x"},
	}}
	ctx := context.Background()
	r, err := e.DebugStep(ctx, d, "cond", nil, map[string]any{"prev": map[string]any{"score": 5}})
	if err != nil || r.Next != "yes" {
		t.Fatalf("条件调试 %+v %v", r, err)
	}
	r, _ = e.DebugStep(ctx, d, "yes", nil, map[string]any{"prev": map[string]any{"score": 5}})
	if r.Status != "succeeded" || asString(r.Output) != "10" {
		t.Fatalf("代码调试 %+v", r)
	}
	r, _ = e.DebugStep(ctx, d, "no", nil, nil)
	if r.Status != "skipped" || r.Note == "" {
		t.Fatalf("写请求调试时不应发送 %+v", r)
	}
	if _, err := e.DebugStep(ctx, d, "zz", nil, nil); err == nil {
		t.Fatal("不存在的步骤应报错")
	}
	if len(e.Runs(10)) != 0 {
		t.Fatal("单步调试不应留下运行记录")
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	d := Definition{ID: "yy", Name: "Y", Steps: []Step{{ID: "a", Type: "code", Code: "return 1", Position: &Position{X: 10, Y: 20}}}}
	src, err := ToYAML(d)
	if err != nil {
		t.Fatal(err)
	}
	back, err := FromYAML(src)
	if err != nil || back.Steps[0].Position.X != 10 || back.Steps[0].Code != "return 1" {
		t.Fatalf("%v %+v", err, back)
	}
	if _, err := FromYAML("id: [oops"); err == nil {
		t.Fatal("坏 YAML 应报错")
	}
}

// 后台执行：请求立即返回 running，取消请求不影响执行，轮询能看到最终结果；审批后的后续步骤同样在后台执行。
func TestAsyncRunAndApprove(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	d := Definition{ID: "bg", Steps: []Step{
		{ID: "wait", Type: "code", Code: "var s = Date.now(); while (Date.now() - s < 150) {} return 1"},
		{ID: "push", Type: "http", Method: "POST", URL: srv.URL + "/notify"},
		{ID: "fin", Type: "end", Output: "{{steps.push.status}}"},
	}}
	e := newTestEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	run, err := e.TestRunWith(ctx, d, nil, "test", true)
	cancel() // 请求结束
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "running" || run.Current != "wait" {
		t.Fatalf("应立即返回运行中：%s %s", run.Status, run.Current)
	}
	poll := func(want string) Run {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if r, ok := e.Get(run.ID); ok && r.Status == want {
				return r
			}
			time.Sleep(20 * time.Millisecond)
		}
		r, _ := e.Get(run.ID)
		t.Fatalf("等不到状态 %s，现在是 %s：%s", want, r.Status, r.Error)
		return r
	}
	poll("waiting_approval")
	run, err = e.ApproveWith(context.Background(), run.ID, true, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "running" {
		t.Fatalf("审批后应立即返回运行中：%s", run.Status)
	}
	done := poll("succeeded")
	if hits != 1 || asString(done.Output) != "200" {
		t.Fatalf("审批后应发送一次：hits=%d output=%v", hits, done.Output)
	}
}

// 大模型节点边生成边把文字写到运行状态上，轮询的页面能看到；完成后清空。
func TestLLMNodeStreamsPartial(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("id: p\nversions:\n  - {version: v1, system: 你是助手, user: \"{{q}}\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ps, err := prompt.Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t)
	e.Prompts, e.Model = ps, &llm.Mock{Delay: 15 * time.Millisecond}
	d := Definition{ID: "stream", Steps: []Step{
		{ID: "gen", Type: "llm", Prompt: "p", Vars: map[string]any{"q": "写一段关于出差报销流程的说明，越详细越好"}},
		{ID: "fin", Type: "end", Output: "{{steps.gen}}"},
	}}
	run, err := e.TestRunWith(context.Background(), d, nil, "test", true)
	if err != nil {
		t.Fatal(err)
	}
	var partial string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r, _ := e.Get(run.ID)
		if r.Partial != "" && partial == "" {
			partial = r.Partial
		}
		if r.Status != "running" {
			if r.Status != "succeeded" || r.Partial != "" {
				t.Fatalf("结束后应成功并清空流式文字：%s %q %s", r.Status, r.Partial, r.Error)
			}
			if partial == "" || !strings.HasPrefix(asString(r.Output), partial) {
				t.Fatalf("运行中应能看到已生成的文字：partial=%q output=%v", partial, r.Output)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("运行没有结束")
}
