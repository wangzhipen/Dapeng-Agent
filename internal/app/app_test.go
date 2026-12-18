package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/agent"
	"github.com/wangzhipen/Dapeng-Agent/internal/eval"
)

// newTestApp 用仓库里的真实配置（提示词、知识库、连接器、工作流）在 Mock 模式下组装整个应用。
func newTestApp(t *testing.T) *App {
	t.Helper()
	// 连接器要先知道模拟系统的地址，所以先起一个转发服务，应用组装好后再接到 a.Biz 上
	var handler http.Handler = http.NotFoundHandler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	cfg := Config{
		ConfigDir: "../..",
		DataDir:   t.TempDir(),
		Timezone:  "Asia/Shanghai",
		LLMMode:   "mock",
		EmbedDim:  512,
		MockBiz:   true,
		PublicURL: srv.URL,
	}
	ctx := context.Background()
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	handler = a.Biz.Handler()
	if err := a.SeedKnowledge(ctx); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestChatAnswersWithCitations(t *testing.T) {
	a := newTestApp(t)
	var events []string
	run, err := a.Agent.Chat(context.Background(), agent.Input{Agent: "helpdesk", Question: "去北京出差住宿标准每晚多少钱？"}, func(e agent.Event) {
		events = append(events, e.Type)
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "done" {
		t.Fatalf("status = %s", run.Status)
	}
	if !strings.Contains(run.Answer, "500") || !strings.Contains(run.Answer, "[1]") {
		t.Fatalf("回答应包含 500 和引用 [1]：%s", run.Answer)
	}
	if len(run.Citations) == 0 || run.Citations[0].Source != "finance/expense-policy.md" {
		t.Fatalf("引用来源不对：%+v", run.Citations)
	}
	joined := strings.Join(events, ",")
	for _, want := range []string{"tool_call", "tool_result", "citations", "done"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("事件流缺少 %s：%s", want, joined)
		}
	}
	if got, ok := a.Traces.Get(run.ID); !ok || got.Status != "done" {
		t.Fatalf("没有记录 trace：%+v", got)
	}
}

func TestWriteToolNeedsConfirmation(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	run, err := a.Agent.Chat(ctx, agent.Input{Agent: "helpdesk", Question: "帮我创建工单：打印机卡纸了"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "waiting_confirm" || run.Pending == nil || run.Pending.Tool != "biz_ticket_create" {
		t.Fatalf("写操作应等待确认：status=%s pending=%+v", run.Status, run.Pending)
	}
	before := len(a.Biz.Tickets())
	run, err = a.Agent.Confirm(ctx, run.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "done" {
		t.Fatalf("确认后应完成：%s", run.Status)
	}
	if after := len(a.Biz.Tickets()); after != before+1 {
		t.Fatalf("工单数 %d → %d，应新增 1 张", before, after)
	}

	// 拒绝时不执行
	run, _ = a.Agent.Chat(ctx, agent.Input{Agent: "helpdesk", Question: "帮我创建工单：显示器坏了"}, nil)
	run, err = a.Agent.Confirm(ctx, run.ID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(a.Biz.Tickets()); n != before+1 {
		t.Fatalf("拒绝后不应创建工单，现在有 %d 张", n)
	}
}

// 等待确认的写操作在服务重启后仍然可以确认：新的运行时从持久化里恢复断点继续执行。
func TestPendingConfirmSurvivesRestart(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	run, err := a.Agent.Chat(ctx, agent.Input{Agent: "helpdesk", Question: "帮我创建工单：打印机卡纸了"}, nil)
	if err != nil || run.Status != "waiting_confirm" {
		t.Fatalf("应等待确认：%v %+v", err, run)
	}
	old := a.Agent
	fresh := agent.New(old.Model, old.Tools, old.Prompts, old.Traces, old.ListProfiles())
	fresh.Pending = old.Pending
	if _, ok := fresh.Waiting(run.ID); !ok {
		t.Fatal("重启后应能查到等待确认的运行")
	}
	before := len(a.Biz.Tickets())
	got, err := fresh.Confirm(ctx, run.ID, true, nil)
	if err != nil || got.Status != "done" {
		t.Fatalf("重启后确认应完成：%v %+v", err, got)
	}
	if after := len(a.Biz.Tickets()); after != before+1 {
		t.Fatalf("工单数 %d → %d，应新增 1 张", before, after)
	}
	if _, err := fresh.Confirm(ctx, run.ID, true, nil); err == nil {
		t.Fatal("同一个操作不能确认两次")
	}
	if _, err := old.Confirm(ctx, run.ID, true, nil); err == nil {
		t.Fatal("旧运行时里的同一个操作也不能再确认")
	}
}

// 运维助手的知识范围是 ops：问报销制度时检索不到 finance 目录的文档。
func TestAgentKnowledgeScope(t *testing.T) {
	a := newTestApp(t)
	run, err := a.Agent.Chat(context.Background(), agent.Input{Agent: "ops", Question: "出差去上海，住宿每晚最多报销多少？"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range run.Citations {
		if !strings.HasPrefix(h.Source, "ops/") {
			t.Fatalf("运维助手不应引用范围外的文档：%s", h.Source)
		}
	}
}

func TestRefusesWithoutKnowledge(t *testing.T) {
	a := newTestApp(t)
	run, err := a.Agent.Chat(context.Background(), agent.Input{Agent: "helpdesk", Question: "公司年会在哪个酒店？"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run.Answer, "没有找到") {
		t.Fatalf("应拒答：%s", run.Answer)
	}
}

func TestTicketTriageWorkflow(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	// 普通工单：直接分派
	run, err := a.Workflows.Start(ctx, "ticket-triage", map[string]string{"ticket_id": "T-1001"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" {
		t.Fatalf("status = %s", run.Status)
	}
	tk, _ := a.Biz.Ticket("T-1001")
	if tk.Assignee != "刘洋" || tk.Status != "processing" {
		t.Fatalf("工单应分派给刘洋：%+v", tk)
	}

	// 高优先级：先等待人工审批
	run, err = a.Workflows.Start(ctx, "ticket-triage", map[string]string{"ticket_id": "T-1003"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "waiting_approval" {
		t.Fatalf("高优先级应等待审批：%s", run.Status)
	}
	if tk, _ := a.Biz.Ticket("T-1003"); tk.Assignee != "" {
		t.Fatalf("审批前不应分派：%+v", tk)
	}
	run, err = a.Workflows.Approve(ctx, run.ID, true, "同意")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for run.Status == "running" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		run, _ = a.Workflows.Get(run.ID)
	}
	if run.Status != "succeeded" {
		t.Fatalf("审批后应完成：%s", run.Status)
	}
	if tk, _ := a.Biz.Ticket("T-1003"); tk.Assignee != "周敏" {
		t.Fatalf("应分派给周敏：%+v", tk)
	}
}

func TestDefaultEvalSet(t *testing.T) {
	a := newTestApp(t)
	cases, err := eval.LoadCases(a.Path("evals", "default.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v1 := eval.Run(ctx, a.Agent, cases, "v1")
	v2 := eval.Run(ctx, a.Agent, cases, "v2")
	if v2.PassRate < 0.9 {
		for _, r := range v2.Results {
			if !r.Pass {
				t.Logf("未通过 %s：%v %s", r.ID, r.Checks, r.Error)
			}
		}
		t.Fatalf("v2 通过率 %.2f 低于 0.9", v2.PassRate)
	}
	if v2.PassRate <= v1.PassRate {
		t.Fatalf("结构化提示词 v2（%.2f）应优于 v1（%.2f）", v2.PassRate, v1.PassRate)
	}
	if !strings.Contains(eval.Compare([]eval.Summary{v1, v2}), "通过率") {
		t.Fatal("对比报告缺少通过率")
	}
}
