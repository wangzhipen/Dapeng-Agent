package eval

import (
	"context"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

type judgeModel struct{ reply string }

func (m judgeModel) Name() string { return "judge" }
func (m judgeModel) Chat(context.Context, llm.Request, func(string)) (llm.Response, error) {
	return llm.Response{Content: m.reply}, nil
}

func TestJudge(t *testing.T) {
	msgs := []llm.Message{{Role: "user", Content: "q"}, {Role: "tool", Name: "knowledge_search", Content: "每晚 500 元"}}
	v := Judge(context.Background(), judgeModel{"好的：```json\n{\"score\": 4, \"reason\": \"金额编造\", \"issues\": [\"800 元\", \" \"]}\n```"}, "住宿多少", "每晚 800 元", msgs)
	if v == nil || v.Score != 0.4 || v.Reason != "金额编造" || len(v.Issues) != 1 {
		t.Fatalf("解析不对：%+v", v)
	}
	if Judge(context.Background(), judgeModel{"{}"}, "q", "a", msgs[:1]) != nil {
		t.Fatal("没有资料时不评")
	}
	if v := Judge(context.Background(), judgeModel{"不是 JSON"}, "q", "a", msgs); v == nil || v.Error == "" {
		t.Fatalf("解析失败应记错误：%+v", v)
	}
	if v := Judge(context.Background(), judgeModel{`{"score": 11}`}, "q", "a", msgs); v == nil || v.Error == "" {
		t.Fatalf("分数越界应记错误：%+v", v)
	}
	checks := map[string]float64{"faithful": 0.7, "tool": 1}
	if _, pass := aggregate(checks); !pass {
		t.Fatal("忠实度 0.7 应算通过")
	}
	checks["faithful"] = 0.6
	if _, pass := aggregate(checks); pass {
		t.Fatal("忠实度 0.6 不应通过")
	}
}
