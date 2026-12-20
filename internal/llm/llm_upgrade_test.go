package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAIReasoningDedupAndFallbacks(t *testing.T) {
	var streamCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["stream"] == true {
			n := atomic.AddInt32(&streamCalls, 1)
			if n == 1 && req["stream_options"] != nil {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"unsupported parameter: stream_options"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			// 模拟网关在每个 chunk 重复发送完整 id 和 name，同时包含 reasoning_content，且不返回 usage
			chunks := []string{
				`{"model":"r1","choices":[{"delta":{"reasoning_content":"先查"}}]}`,
				`{"choices":[{"delta":{"reasoning":"再算"}}]}`,
				`{"choices":[{"delta":{"content":"结果"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","function":{"name":"biz_ticket_get","arguments":"{\"id\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","function":{"name":"biz_ticket_get","arguments":"\"T-1001\"}"}}]},"finish_reason":"tool_calls"}]}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		if rf, ok := req["response_format"].(map[string]any); ok && rf["type"] == "json_schema" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"json_schema not supported"}`)
			return
		}
		fmt.Fprint(w, `{"model":"r1","choices":[{"message":{"role":"assistant","reasoning_content":"思路","content":"{\"ok\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "r1", "", 0)
	var reason, content strings.Builder
	resp, err := c.Chat(context.Background(), Request{
		Messages:    []Message{{Role: "user", Content: "查 T-1001"}},
		OnReasoning: func(s string) { reason.WriteString(s) },
	}, func(s string) { content.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if streamCalls != 2 {
		t.Fatalf("遇到 stream_options 400 应自动降级重试，实际调用 %d 次", streamCalls)
	}
	if reason.String() != "先查再算" || resp.Reasoning != "先查再算" || content.String() != "结果" {
		t.Fatalf("reasoning/content 解析不对：%q / %q / %q", reason.String(), resp.Reasoning, content.String())
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_9" || resp.ToolCalls[0].Name != "biz_ticket_get" || resp.ToolCalls[0].Arguments != `{"id":"T-1001"}` {
		t.Fatalf("重复 id/name 去重失败：%+v", resp.ToolCalls)
	}
	if resp.Usage.TotalTokens <= 0 {
		t.Fatalf("服务端未返回 usage 时应本地估算兜底：%+v", resp.Usage)
	}

	// JSONSchema 遇到 400 自动降级为 json_object
	var nonStreamReason string
	resp2, err := c.Chat(context.Background(), Request{
		Messages:    []Message{{Role: "user", Content: "hi"}},
		JSONSchema:  &JSONSchema{Name: "test", Schema: map[string]any{"type": "object"}},
		OnReasoning: func(s string) { nonStreamReason = s },
	}, nil)
	if err != nil || resp2.Content != `{"ok":true}` || nonStreamReason != "思路" {
		t.Fatalf("JSONSchema 降级或非流式 reasoning 失败：%+v %q %v", resp2, nonStreamReason, err)
	}
}

type stubChat struct {
	name    string
	replies []string
	errs    []error
	calls   int
}

func (s *stubChat) Name() string { return s.name }
func (s *stubChat) Chat(_ context.Context, _ Request, onDelta func(string)) (Response, error) {
	i := s.calls
	s.calls++
	if i < len(s.errs) && s.errs[i] != nil {
		return Response{}, s.errs[i]
	}
	txt := ""
	if i < len(s.replies) {
		txt = s.replies[i]
	}
	if onDelta != nil && txt != "" {
		onDelta(txt)
	}
	return Response{Content: txt, Usage: Usage{TotalTokens: 10}}, nil
}

func TestFallbackAndCompleteJSON(t *testing.T) {
	primary := &stubChat{name: "p", errs: []error{&ErrProvider{Status: 503, Body: "overload"}}}
	backup := &stubChat{name: "b", replies: []string{"backup ok"}}
	fb := NewFallback(primary, backup)
	resp, err := fb.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil || resp.Content != "backup ok" {
		t.Fatalf("主模型 503 应切到备选模型：%+v %v", resp, err)
	}
	// 401 鉴权错误不静默切换
	authFail := &stubChat{name: "p", errs: []error{&ErrProvider{Status: 401, Body: "bad key"}}}
	fb2 := NewFallback(authFail, &stubChat{name: "b", replies: []string{"should not run"}})
	if _, err := fb2.Chat(context.Background(), Request{}, nil); err == nil {
		t.Fatal("401 不应静默故障转移")
	}

	// CompleteJSON 首次格式错误自动重试一次
	repair := &stubChat{name: "r", replies: []string{"不是 JSON", "```json\n{\"score\":9}\n```"}}
	type out struct {
		Score int `json:"score"`
	}
	v, r, err := CompleteJSON[out](context.Background(), repair, Request{Messages: []Message{{Role: "user", Content: "打分"}}})
	if err != nil || v.Score != 9 || repair.calls != 2 || r.Usage.TotalTokens != 20 {
		t.Fatalf("CompleteJSON 重试失败：%+v %+v %v", v, r, err)
	}
}

func TestFitMessagesBudgetAndCachedEmbedder(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "系统规则"},
		{Role: "user", Content: strings.Repeat("很长的历史问题", 40)},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "1", Name: "t", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "1", Content: strings.Repeat("很长的工具结果", 40)},
		{Role: "assistant", Content: "旧回答"},
		{Role: "user", Content: "最新问题"},
	}
	fitted := FitMessages(msgs, 120)
	if fitted[0].Role != "system" || fitted[len(fitted)-1].Content != "最新问题" {
		t.Fatalf("裁剪后必须保留 system 与最新消息：%+v", fitted)
	}
	if len(fitted) > 2 && fitted[1].Role == "tool" {
		t.Fatalf("裁剪后不能留下孤立 tool 消息：%+v", fitted)
	}

	var calls int
	inner := &countingEmbedder{inner: NewHashEmbedder(32), calls: &calls}
	cached := NewCachedEmbedder(inner, 4)
	v1, err := cached.Embed(context.Background(), []string{"甲", "乙", "甲"})
	if err != nil || len(v1) != 3 || calls != 1 {
		t.Fatalf("首次批量应去重只调 1 次：%v %d", err, calls)
	}
	v2, err := cached.Embed(context.Background(), []string{"乙", "甲"})
	if err != nil || len(v2) != 2 || calls != 1 {
		t.Fatalf("命中缓存不应再调底层：%v %d", err, calls)
	}
	if inner.texts != 2 {
		t.Fatalf("底层总共应只向量化 2 条不同文本，实际 %d", inner.texts)
	}
}

type countingEmbedder struct {
	inner Embedder
	calls *int
	texts int
}

func (c *countingEmbedder) Dimension() int { return c.inner.Dimension() }
func (c *countingEmbedder) Name() string   { return c.inner.Name() }
func (c *countingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, errors.New("empty")
	}
	*c.calls++
	c.texts += len(texts)
	return c.inner.Embed(ctx, texts)
}
