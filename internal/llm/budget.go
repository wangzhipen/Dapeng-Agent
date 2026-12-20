package llm

import (
	"unicode"
)

// EstimateTokens 用零依赖的启发式规则估算一段文本的 token 数：
//   - 中文/日韩字符：约 1 字 ≈ 1.5 token（保守估高一点，避免超上下文）；
//   - ASCII 字母/数字/标点：约 4 字符 ≈ 1 token。
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	cjk, other := 0, 0
	for _, r := range text {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjk++
		} else {
			other++
		}
	}
	n := (cjk*3+1)/2 + (other+3)/4
	if n < 1 {
		return 1
	}
	return n
}

// EstimateMessageTokens 估算单条对话消息（含角色、内容和工具调用）的 token 数。
func EstimateMessageTokens(m Message) int {
	n := 4 + EstimateTokens(m.Content)
	for _, tc := range m.ToolCalls {
		n += 8 + EstimateTokens(tc.Name) + EstimateTokens(tc.Arguments)
	}
	return n
}

// EstimateMessagesTokens 估算整组对话消息的 token 数。
func EstimateMessagesTokens(msgs []Message) int {
	total := 3
	for _, m := range msgs {
		total += EstimateMessageTokens(m)
	}
	return total
}

// FitMessages 在 maxTokens 预算内裁剪历史消息：
//   - 始终保留索引 0 的 system 消息（若存在）以及最后一条消息（当前提问或最新工具结果）；
//   - 超预算时从最早的历史消息开始丢弃，并保证不会留下孤立的 role="tool" 消息。
func FitMessages(msgs []Message, maxTokens int) []Message {
	if maxTokens <= 0 || len(msgs) <= 2 || EstimateMessagesTokens(msgs) <= maxTokens {
		return msgs
	}
	hasSys := msgs[0].Role == "system"
	start := 0
	budget := maxTokens - 3
	var head []Message
	if hasSys {
		head = append(head, msgs[0])
		budget -= EstimateMessageTokens(msgs[0])
		start = 1
	}
	// 始终保留最后一条消息
	last := msgs[len(msgs)-1]
	budget -= EstimateMessageTokens(last)
	middle := msgs[start : len(msgs)-1]

	// 从后往前尽可能多地保留最近消息
	keepFrom := len(middle)
	for i := len(middle) - 1; i >= 0; i-- {
		cost := EstimateMessageTokens(middle[i])
		if cost > budget {
			break
		}
		budget -= cost
		keepFrom = i
	}
	kept := middle[keepFrom:]
	// 丢掉开头的孤立 tool 消息，避免 OpenAI 网关报 "tool message must follow assistant tool_calls"
	for len(kept) > 0 && kept[0].Role == "tool" {
		kept = kept[1:]
	}
	out := make([]Message, 0, len(head)+len(kept)+1)
	out = append(out, head...)
	out = append(out, kept...)
	out = append(out, last)
	return out
}
