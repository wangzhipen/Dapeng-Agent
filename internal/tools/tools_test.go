package tools

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/bizmock"
	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

func TestCalculator(t *testing.T) {
	cases := map[string]float64{"1+2*3": 7, "(1+2)*3": 9, "500*3+100*3": 1800, "-4/2": -2}
	for expr, want := range cases {
		got, err := Eval(expr)
		if err != nil || got != want {
			t.Fatalf("%s = %v, %v；期望 %v", expr, got, err, want)
		}
	}
	for _, bad := range []string{"1/0", "os.Exit(1)", "1+", ""} {
		if _, err := Eval(bad); err == nil {
			t.Fatalf("%q 应报错", bad)
		}
	}
}

func TestParseArgsValidatesSchema(t *testing.T) {
	tool := &Tool{Spec: llm.ToolSpec{Name: "t", Parameters: Schema([]string{"id"}, map[string]map[string]any{
		"id":    {"type": "string"},
		"limit": {"type": "integer"},
	})}}
	if _, err := ParseArgs(tool, `{"limit": 3}`); err == nil {
		t.Fatal("缺少必填参数应报错")
	}
	if _, err := ParseArgs(tool, `{"id": 1}`); err == nil {
		t.Fatal("类型错误应报错")
	}
	if _, err := ParseArgs(tool, `not json`); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
	args, err := ParseArgs(tool, `{"id": "T-1", "limit": 2}`)
	if err != nil || args["id"] != "T-1" {
		t.Fatalf("合法参数解析失败：%v %v", args, err)
	}
}

func TestCheckReadOnlySQL(t *testing.T) {
	ok := []string{"SELECT * FROM t", "with a as (select 1) select * from a", "select 1;"}
	bad := []string{"DELETE FROM t", "select 1; drop table t", "update t set a=1", "insert into t values (1)"}
	for _, q := range ok {
		if err := CheckReadOnlySQL(q); err != nil {
			t.Fatalf("%q 应允许：%v", q, err)
		}
	}
	for _, q := range bad {
		if err := CheckReadOnlySQL(q); err == nil {
			t.Fatalf("%q 应拒绝", q)
		}
	}
}

func TestExpandEnvNested(t *testing.T) {
	t.Setenv("DAPENG_TEST_PANEL", "")
	got := ExpandEnv("${DAPENG_TEST_PANEL:-${SELF_URL}/mock/panel}", map[string]string{"SELF_URL": "http://x"})
	if got != "http://x/mock/panel" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("DAPENG_TEST_PANEL", "https://panel.example.com")
	got = ExpandEnv("${DAPENG_TEST_PANEL:-${SELF_URL}/mock/panel}", map[string]string{"SELF_URL": "http://x"})
	if got != "https://panel.example.com" {
		t.Fatalf("got %q", got)
	}
}

func TestHTTPConnectorAgainstMockSystem(t *testing.T) {
	srv := httptest.NewServer(bizmock.New().Handler())
	defer srv.Close()
	reg := NewRegistry()
	path, _ := filepath.Abs("../../connectors.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Skip("找不到 connectors.yaml")
	}
	names, err := LoadConnectors(reg, path, map[string]string{"SELF_URL": srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 {
		t.Fatalf("应加载 biz 和 panel 两个连接器：%v", names)
	}
	tool, ok := reg.Get("biz_ticket_get")
	if !ok {
		t.Fatal("缺少 biz_ticket_get")
	}
	out, err := tool.Run(context.Background(), map[string]any{"id": "T-1001"})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := out.(map[string]any); m["title"] != "VPN 连不上" {
		t.Fatalf("结果不对：%v", out)
	}
	create, _ := reg.Get("biz_ticket_create")
	if !create.Risk.NeedsConfirm() {
		t.Fatal("创建工单是写操作，应需要确认")
	}
	// 带上调用者时，业务系统用它作报修人；没有调用者时用默认值
	ctx := WithActor(context.Background(), Actor{Email: "lina@example.com", Name: "李娜", Workspace: "default"})
	made, err := create.Run(ctx, map[string]any{"title": "投影仪坏了", "description": "3 楼会议室"})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := made.(map[string]any); m["reporter"] != "李娜" {
		t.Fatalf("报修人应为调用者：%v", made)
	}
	made, _ = create.Run(context.Background(), map[string]any{"title": "打印机卡纸", "description": "5 楼"})
	if m, _ := made.(map[string]any); m["reporter"] != "智能助手" {
		t.Fatalf("没有调用者时报修人应为默认值：%v", made)
	}
	// 路径参数会被转义，不能拼出别的接口
	if _, err := tool.Run(context.Background(), map[string]any{"id": "../orders/SO-20261201"}); err == nil {
		t.Fatal("非法 id 应返回错误")
	}
}
