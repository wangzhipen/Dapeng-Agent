package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// Options 是评测的可选项。
type Options struct {
	// Judge 打开后，让对话模型给每条回答打「忠实度」：回答里的事实是否都能在检索片段和工具结果里找到依据。
	// 规则打分只能看关键词出没出现，看不出「关键词对了但数字编错了」，这一项补上这个缺口；代价是每条用例多一次模型调用。
	Judge bool
}

// Verdict 是评审模型给一条回答的意见。
type Verdict struct {
	Score  float64  `json:"score"`            // 0~1
	Reason string   `json:"reason,omitempty"` // 一句话理由
	Issues []string `json:"issues,omitempty"` // 没有依据或与原文矛盾的说法
	Error  string   `json:"error,omitempty"`
}

const judgeSystem = `你是企业知识问答的质量评审员。给你：用户问题、助手回答、助手当时拿到的资料（知识库片段和工具查询结果）。
判断回答是否「忠实」：回答里的每个事实（数字、金额、天数、条件、流程、状态）都能在资料里找到依据，没有编造，也没有和资料矛盾。
- 基于资料的合理推算（例如 3 晚 × 500 元 = 1500 元）算有依据；
- 礼貌用语、建议用户联系某部门这类通用说法不算事实；
- 资料不足时如实说明「没有找到」算忠实。
只输出 JSON：{"score": 0到10的整数, "reason": "一句话理由", "issues": ["没有依据或矛盾的说法，没有就留空"]}`

// evidenceOf 把运行里助手看到的资料（工具结果，其中已包含知识库片段）拼成一段文字，太长截断。
func evidenceOf(msgs []llm.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.Role != "tool" {
			continue
		}
		fmt.Fprintf(&b, "【%s】%s\n", m.Name, m.Content)
		if b.Len() > 12000 {
			break
		}
	}
	s := b.String()
	if r := []rune(s); len(r) > 6000 {
		s = string(r[:6000]) + "…(已截断)"
	}
	return s
}

// Judge 让评审模型给一条回答打忠实度。没有任何资料（没调用工具）时不评，返回 nil。
func Judge(ctx context.Context, model llm.ChatModel, question, answer string, msgs []llm.Message) *Verdict {
	evidence := evidenceOf(msgs)
	if strings.TrimSpace(evidence) == "" || strings.TrimSpace(answer) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	user := "用户问题：\n" + question + "\n\n助手回答：\n" + answer + "\n\n助手拿到的资料：\n" + evidence
	resp, err := model.Chat(ctx, llm.Request{
		Messages:    []llm.Message{{Role: "system", Content: judgeSystem}, {Role: "user", Content: user}},
		Temperature: 0, MaxTokens: 400, JSON: true,
	}, nil)
	if err != nil {
		return &Verdict{Error: err.Error()}
	}
	v, err := parseVerdict(resp.Content)
	if err != nil {
		return &Verdict{Error: err.Error()}
	}
	return v
}

func parseVerdict(content string) (*Verdict, error) {
	i, j := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if i < 0 || j <= i {
		return nil, fmt.Errorf("评审模型没有返回 JSON")
	}
	var raw struct {
		Score  float64  `json:"score"`
		Reason string   `json:"reason"`
		Issues []string `json:"issues"`
	}
	if err := json.Unmarshal([]byte(content[i:j+1]), &raw); err != nil {
		return nil, fmt.Errorf("评审结果解析失败：%w", err)
	}
	if raw.Score < 0 || raw.Score > 10 {
		return nil, fmt.Errorf("评审分数超出范围：%v", raw.Score)
	}
	v := &Verdict{Score: round(raw.Score / 10), Reason: strings.TrimSpace(raw.Reason)}
	for _, s := range raw.Issues {
		if s = strings.TrimSpace(s); s != "" {
			v.Issues = append(v.Issues, s)
		}
	}
	return v, nil
}
