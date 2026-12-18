package agent

import (
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// Turn 是之前的一条消息。ToolData 是助手那一轮工具查到的数据（前端截断后传回），
// 用户接着追问「第二个工单是谁提的」时，模型还能看到上一轮查到的列表，不用重查或者猜。
type Turn struct {
	Role     string `json:"role"`
	Content  string `json:"content"`
	ToolData string `json:"toolData,omitempty"`
}

const (
	keepFull      = 20   // 最近 10 轮原样保留
	keepCompact   = 40   // 再往前 20 轮压缩成一段回顾
	toolDataTurns = 3    // 只给最近 3 轮回答附上工具数据
	toolDataRunes = 1500 // 每轮工具数据最多保留的字数
)

// historyMessages 把之前的对话整理成发给模型的消息：
//   - 最近 10 轮原样保留，最近 3 轮回答后面附上当时工具查到的数据；
//   - 更早的 20 轮压缩成「用户问了什么、回答了什么」的简短回顾，放在一条系统消息里；
//   - 再往前的丢掉。
func historyMessages(hist []Turn) []llm.Message {
	var turns []Turn
	for _, t := range hist {
		if (t.Role == "user" || t.Role == "assistant") && strings.TrimSpace(t.Content) != "" {
			turns = append(turns, t)
		}
	}
	var out []llm.Message
	if len(turns) > keepFull {
		old := turns[:len(turns)-keepFull]
		turns = turns[len(turns)-keepFull:]
		if len(old) > keepCompact {
			old = old[len(old)-keepCompact:]
		}
		var b strings.Builder
		b.WriteString("更早的对话回顾（已压缩，只供理解上下文；需要准确数据时请重新查询）：\n")
		for _, t := range old {
			if t.Role == "user" {
				b.WriteString("- 用户：" + oneLine(t.Content, 80) + "\n")
			} else {
				b.WriteString("  助手：" + oneLine(t.Content, 120) + "\n")
			}
		}
		out = append(out, llm.Message{Role: "system", Content: b.String()})
	}
	withData := 0
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "assistant" && strings.TrimSpace(turns[i].ToolData) != "" && withData < toolDataTurns {
			withData++
			turns[i].Content += "\n\n[这一轮工具查到的数据，供后续追问参考]\n" + truncate(strings.TrimSpace(turns[i].ToolData), toolDataRunes)
		}
	}
	for _, t := range turns {
		out = append(out, llm.Message{Role: t.Role, Content: t.Content})
	}
	return out
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
