package tools

import (
	"context"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

func TestFindSimilar(t *testing.T) {
	reg := NewRegistry()
	list := &Tool{Spec: llm.ToolSpec{Name: "ticket_list"}, Risk: RiskRead, Run: func(_ context.Context, args map[string]any) (any, error) {
		if args["status"] != "open" {
			t.Errorf("查重参数不对：%v", args)
		}
		return map[string]any{"tickets": []any{
			map[string]any{"id": "T-1001", "title": "VPN 连不上", "description": "在家办公时公司 VPN 一直提示认证失败，已经重启过客户端。", "status": "open"},
			map[string]any{"id": "T-1003", "title": "订单系统生产环境无法下单", "description": "生产环境下单接口全部报 500。", "status": "open"},
		}}, nil
	}}
	create := &Tool{Spec: llm.ToolSpec{Name: "ticket_create"}, Risk: RiskWrite, Dedupe: &DedupeSpec{Tool: "ticket_list", Args: map[string]any{"status": "open"}, List: "tickets", Fields: []string{"title", "description"}}}
	if err := reg.Register(list); err != nil {
		t.Fatal(err)
	}

	sim, err := FindSimilar(context.Background(), reg, create, map[string]any{"title": "VPN 连接失败", "description": "VPN 一直提示认证失败，连不上公司内网"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sim) != 1 || sim[0].ID != "T-1001" || sim[0].Title != "VPN 连不上" || sim[0].Fields["status"] != "open" {
		t.Fatalf("应找到相同的 VPN 工单：%+v", sim)
	}

	sim, _ = FindSimilar(context.Background(), reg, create, map[string]any{"title": "三楼打印机卡纸", "description": "三楼的打印机打不出来"})
	if len(sim) != 0 {
		t.Fatalf("不相关的不应提示：%+v", sim)
	}

	// 查重接口必须是只读的
	write := &Tool{Spec: llm.ToolSpec{Name: "danger_list"}, Risk: RiskWrite, Run: list.Run}
	_ = reg.Register(write)
	create.Dedupe.Tool = "danger_list"
	if _, err := FindSimilar(context.Background(), reg, create, map[string]any{"title": "VPN"}); err == nil {
		t.Fatal("写接口不能用来查重")
	}
}
