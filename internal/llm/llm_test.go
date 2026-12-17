package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeOpenAI 模拟一个 OpenAI 兼容服务：流式返回分两段拼接的工具调用参数，非流式返回普通文本。
func fakeOpenAI(t *testing.T, calls *int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		switch r.URL.Path {
		case "/v1/chat/completions":
			*calls++
			if *calls == 1 {
				// 第一次返回 429，验证重试
				w.WriteHeader(429)
				return
			}
			if req["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				chunks := []string{
					`{"model":"gpt-test","choices":[{"delta":{"content":"让我查一下"}}]}`,
					`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"biz_ticket_get","arguments":"{\"id\":"}}]}}]}`,
					`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"T-1001\"}"}}]},"finish_reason":"tool_calls"}]}`,
					`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
				}
				for _, c := range chunks {
					fmt.Fprintf(w, "data: %s\n\n", c)
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			fmt.Fprint(w, `{"model":"gpt-test","choices":[{"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`)
		case "/v1/embeddings":
			inputs, _ := req["input"].([]any)
			var data []string
			for i := range inputs {
				data = append(data, fmt.Sprintf(`{"index":%d,"embedding":[3,4]}`, i))
			}
			fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(data, ","))
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestOpenAIStreamingToolCalls(t *testing.T) {
	calls := 0
	srv := fakeOpenAI(t, &calls)
	defer srv.Close()
	c := NewOpenAI(srv.URL+"/v1", "test-key", "gpt-test", "emb-test", 2)

	var deltas strings.Builder
	resp, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "查 T-1001"}},
		Tools: []ToolSpec{{Name: "biz_ticket_get", Parameters: map[string]any{"type": "object"}}}}, func(s string) { deltas.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("429 后应重试一次，实际请求 %d 次", calls)
	}
	if deltas.String() != "让我查一下" {
		t.Fatalf("流式文本：%q", deltas.String())
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "biz_ticket_get" || resp.ToolCalls[0].Arguments != `{"id":"T-1001"}` {
		t.Fatalf("工具调用拼接错误：%+v", resp.ToolCalls)
	}
	if resp.Usage.TotalTokens != 15 {
		t.Fatalf("usage：%+v", resp.Usage)
	}

	resp, err = c.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil || resp.Content != "你好" {
		t.Fatalf("非流式：%+v %v", resp, err)
	}

	vecs, err := c.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(vecs) != 2 {
		t.Fatalf("embed：%v %v", vecs, err)
	}
	if v := vecs[0]; v[0] < 0.59 || v[0] > 0.61 {
		t.Fatalf("向量应归一化：%v", v)
	}

	bad := NewOpenAI(srv.URL+"/v1", "wrong", "gpt-test", "", 2)
	if _, err := bad.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}, nil); err == nil {
		t.Fatal("密钥错误应返回错误")
	}
}

func TestMockRoutesToolsAndHashEmbedding(t *testing.T) {
	m := &Mock{}
	resp, err := m.Chat(context.Background(), Request{
		Messages: []Message{{Role: "system", Content: "回答要带引用"}, {Role: "user", Content: "帮我查一下工单 T-1003"}},
		Tools:    []ToolSpec{{Name: "biz_ticket_get"}, {Name: "knowledge_search"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "biz_ticket_get" {
		t.Fatalf("应路由到 biz_ticket_get：%+v", resp.ToolCalls)
	}
	e := NewHashEmbedder(256)
	v, _ := e.Embed(context.Background(), []string{"VPN 连不上", "VPN 无法连接", "报销发票抬头"})
	if Cosine(v[0], v[1]) <= Cosine(v[0], v[2]) {
		t.Fatal("相近句子的相似度应更高")
	}
}

func TestUsageTypeHasTotal(t *testing.T) {
	var u Usage
	_ = json.Unmarshal([]byte(`{"total_tokens":7}`), &u)
	if u.TotalTokens != 7 {
		t.Fatal("Usage JSON 字段名不对")
	}
}
