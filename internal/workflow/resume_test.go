package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// TestResumeInterrupted 模拟服务在运行中途退出：运行记录停在 running，重启后按步骤类型续跑、转审批或标记失败。
func TestResumeInterrupted(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	defs := map[string]Definition{
		"readonly": {ID: "readonly", Steps: []Step{
			{ID: "a", Type: "set", Vars: map[string]any{"x": "1"}},
			{ID: "b", Type: "code", Code: "return steps.a.x + '-done'"},
			{ID: "fin", Type: "end", Output: "{{steps.b}}"},
		}},
		"write": {ID: "write", Steps: []Step{
			{ID: "a", Type: "set", Vars: map[string]any{"x": "1"}},
			{ID: "post", Type: "http", Method: "POST", URL: srv.URL, AutoApprove: true},
			{ID: "fin", Type: "end"},
		}},
		"loopwrite": {ID: "loopwrite", Steps: []Step{
			{ID: "l", Type: "loop", Items: "[1,2]", Do: &Step{Type: "http", Method: "POST", URL: srv.URL, AutoApprove: true}},
			{ID: "fin", Type: "end"},
		}},
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	col := store.Of(fs, "workflow_run", "ws")
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Minute)
	put := func(r *Run) {
		r.CreatedAt, r.Inputs = at, map[string]string{}
		if err := col.Put(ctx, r.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	setDone := StepResult{ID: "a", Type: "set", Status: "succeeded", Output: map[string]any{"x": "1"}}
	put(&Run{ID: "r_read", Workflow: "readonly", Status: "running", Current: "b", Steps: []StepResult{setDone}, Partial: "半截输出"})
	put(&Run{ID: "r_write", Workflow: "write", Status: "running", Current: "post", Steps: []StepResult{setDone}})
	put(&Run{ID: "r_loop", Workflow: "loopwrite", Status: "running", Current: "l"})
	put(&Run{ID: "r_gone", Workflow: "deleted-flow", Status: "running", Current: "a"})
	put(&Run{ID: "r_crashy", Workflow: "readonly", Status: "running", Current: "b", Steps: []StepResult{setDone}, Resumed: maxResumes})

	e, err := NewEngine(defs, col)
	if err != nil {
		t.Fatal(err)
	}
	// 只创建引擎（命令行工具就是这样）不能改动正在运行的记录
	if r, _ := e.Get("r_read"); r.Status != "running" {
		t.Fatalf("创建引擎时不应改动运行中的记录，得到 %s", r.Status)
	}

	res := e.ResumeInterrupted(ctx)
	if res.Resumed != 1 || res.Gated != 1 || res.Failed != 3 {
		t.Fatalf("统计 = %+v", res)
	}

	// 只读步骤：从中断的步骤接着跑完，前面的输出还在
	deadline := time.Now().Add(5 * time.Second)
	var r Run
	for time.Now().Before(deadline) {
		if r, _ = e.Get("r_read"); r.Status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r.Status != "succeeded" || r.Output != "1-done" || r.Resumed != 1 || r.Partial != "" {
		t.Fatalf("只读流程应续跑成功：%+v", r)
	}
	if len(r.Steps) != 3 || r.Steps[0].ID != "a" || r.Steps[1].ID != "b" {
		t.Fatalf("步骤 = %+v", r.Steps)
	}

	// 写操作：不自动重跑，改成等人确认
	w, _ := e.Get("r_write")
	if w.Status != "waiting_approval" || !strings.Contains(w.Approval, "执行了一半") || posts.Load() != 0 {
		t.Fatalf("写操作应等待确认且不能自动发请求：%+v posts=%d", w, posts.Load())
	}
	w, err = e.Approve(ctx, "r_write", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if w.Status != "succeeded" || posts.Load() != 1 {
		t.Fatalf("同意后应重新执行一次写操作：%s posts=%d", w.Status, posts.Load())
	}

	for id, want := range map[string]string{"r_loop": "循环", "r_gone": "已经删除", "r_crashy": "不再续跑"} {
		got, _ := e.Get(id)
		if got.Status != "failed" || !strings.Contains(got.Error, want) {
			t.Errorf("%s 应失败并说明原因（%s）：%s %s", id, want, got.Status, got.Error)
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("循环里的写操作不应被重跑，posts=%d", posts.Load())
	}

	// 再启动一次：已经处理过的记录不会重复处理
	e2, err := NewEngine(defs, col)
	if err != nil {
		t.Fatal(err)
	}
	if res := e2.ResumeInterrupted(ctx); res != (ResumeResult{}) {
		t.Fatalf("第二次启动不应再处理：%+v", res)
	}
}
