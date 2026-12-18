package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
)

func TestHistoryKeepsToolDataAndCompacts(t *testing.T) {
	var hist []Turn
	for i := 1; i <= 15; i++ {
		hist = append(hist, Turn{Role: "user", Content: fmt.Sprintf("问题%d", i)})
		hist = append(hist, Turn{Role: "assistant", Content: fmt.Sprintf("回答%d", i), ToolData: fmt.Sprintf("biz_ticket_list → T-%d", i)})
	}
	hist = append(hist, Turn{Role: "tool", Content: "忽略"}, Turn{Role: "user", Content: "  "})
	msgs := historyMessages(hist)
	if msgs[0].Role != "system" || !strings.Contains(msgs[0].Content, "问题1") || !strings.Contains(msgs[0].Content, "回答5") || strings.Contains(msgs[0].Content, "问题6") {
		t.Fatalf("前 5 轮应压缩成回顾：%q", msgs[0].Content)
	}
	if len(msgs) != 21 {
		t.Fatalf("应为 1 条回顾 + 最近 10 轮（20 条），实际 %d", len(msgs))
	}
	withData := 0
	for _, m := range msgs[1:] {
		if strings.Contains(m.Content, "工具查到的数据") {
			withData++
		}
	}
	if withData != 3 || !strings.Contains(msgs[len(msgs)-1].Content, "T-15") || strings.Contains(msgs[len(msgs)-7].Content, "T-12") {
		t.Fatalf("只有最近 3 轮回答附工具数据，实际 %d", withData)
	}
	if got := historyMessages([]Turn{{Role: "user", Content: "你好"}}); len(got) != 1 || got[0].Content != "你好" {
		t.Fatalf("短对话原样保留：%+v", got)
	}
}

func TestUnverifiedNumbers(t *testing.T) {
	msgs := []llm.Message{
		{Role: "user", Content: "出差 3 晚住宿能报多少？"},
		{Role: "tool", Content: `{"hits":[...]}`},
		{Role: "assistant", Content: "答案"},
	}
	cites := []rag.Hit{{Text: "一线城市住宿标准每晚 500 元，单笔超过 1,000.00 元需审批"}}
	answer := "1. 一线城市每晚 500 元 [1]\n2. 3 晚共 1500 元，超过 1000 元需审批；有效期 30 天"
	got := UnverifiedNumbers(answer, msgs, cites)
	if strings.Join(got, ",") != "1500,30" {
		t.Fatalf("应只列出资料里没有的数字（序号、引用编号不算，1,000.00 = 1000）：%v", got)
	}
	// 写出来的算式：左边有出处且算对了，结果算有出处；算错了照样提示
	calc := "上海 3 晚：500 × 3 = 1500 元；合计 1500 + 1,000 = 2500 元；另 500*3=1600"
	if got := UnverifiedNumbers(calc, msgs, cites); strings.Join(got, ",") != "1600" {
		t.Fatalf("算对的结果不应提示、算错的应提示：%v", got)
	}
	if UnverifiedNumbers("没有找到相关资料", msgs, cites) != nil {
		t.Fatal("没有数字时返回 nil")
	}
}
