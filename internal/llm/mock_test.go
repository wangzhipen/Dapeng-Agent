package llm

import "testing"

func TestTicketTitle(t *testing.T) {
	cases := map[string]string{
		"帮我创建工单：3 楼会议室的投影仪坏了，优先级中": "3 楼会议室的投影仪坏了",
		"帮我创建工单：打印机卡纸，三楼的打印机打不出来":  "打印机卡纸，三楼的打印机打不出来",
		"报修：空调不制冷": "报修：空调不制冷",
	}
	for in, want := range cases {
		if got := ticketTitle(in); got != want {
			t.Errorf("ticketTitle(%q) = %q, want %q", in, got, want)
		}
	}
	if p := guessPriority("帮我创建工单：服务器宕机，优先级低"); p != "low" {
		t.Errorf("显式优先级应优先：%s", p)
	}
}
