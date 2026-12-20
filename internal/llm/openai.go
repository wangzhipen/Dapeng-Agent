package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OpenAI 是 OpenAI 兼容协议的客户端（/chat/completions 与 /embeddings）。
type OpenAI struct {
	BaseURL    string // 例如 https://api.openai.com/v1、https://dashscope.aliyuncs.com/compatible-mode/v1
	APIKey     string
	Model      string
	EmbedModel string
	EmbedDim   int
	HTTP       *http.Client
	// StreamIdleTimeout 控制流式输出连续无数据的空闲超时（默认 90s），避免长推理/长回答被总超时误杀。
	StreamIdleTimeout time.Duration
	// MaxRetries 对 429 / 5xx / 网络错误做带抖动的指数退避重试。
	MaxRetries int
}

// NewOpenAI 创建客户端。默认不设置硬死整个流式生命周期的 Client.Timeout，
// 改为 ResponseHeaderTimeout（60s）+ 流式空闲超时（90s），保证长回答不断流且卡死能及时退出。
func NewOpenAI(baseURL, apiKey, model, embedModel string, embedDim int) *OpenAI {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &OpenAI{
		BaseURL:           strings.TrimRight(baseURL, "/"),
		APIKey:            apiKey,
		Model:             model,
		EmbedModel:        embedModel,
		EmbedDim:          embedDim,
		HTTP:              &http.Client{Transport: tr},
		StreamIdleTimeout: 90 * time.Second,
		MaxRetries:        2,
	}
}

func (c *OpenAI) Name() string {
	if c.Model == "" && c.EmbedModel != "" {
		// 只用作向量模型时，名字里带上模型和维度：换了向量模型，知识库索引就分开保存，不会混用
		return fmt.Sprintf("openai-embed:%s:%d", c.EmbedModel, c.EmbedDim)
	}
	return "openai:" + c.Model
}

// ErrProvider 是模型服务返回的错误。
type ErrProvider struct {
	Status int
	Body   string
}

func (e *ErrProvider) Error() string {
	return fmt.Sprintf("模型服务返回 %d: %s", e.Status, truncate(e.Body, 300))
}

func (c *OpenAI) post(ctx context.Context, path string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	var lastErr error
	var retryAfter time.Duration
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt*attempt)*500*time.Millisecond + time.Duration(rand.IntN(250))*time.Millisecond
			if retryAfter > 0 {
				wait = min(retryAfter, 10*time.Second)
				retryAfter = 0
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.APIKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			if sec, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && sec > 0 {
				retryAfter = time.Duration(sec) * time.Second
			}
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = &ErrProvider{Status: resp.StatusCode, Body: string(b)}
			continue
		}
		if resp.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return nil, &ErrProvider{Status: resp.StatusCode, Body: string(b)}
		}
		return resp, nil
	}
	return nil, lastErr
}

type wireMessage struct {
	Role             string         `json:"role"`
	Content          *string        `json:"content"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Reasoning        string         `json:"reasoning,omitempty"`
	Name             string         `json:"name,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
}

type wireToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

func toWire(msgs []Message) []wireMessage {
	out := make([]wireMessage, 0, len(msgs))
	for _, m := range msgs {
		content := m.Content
		w := wireMessage{Role: m.Role, Content: &content, ToolCallID: m.ToolCallID}
		if m.Role == "user" {
			w.Name = m.Name // tool 消息不带 name：部分兼容网关会拒绝
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 && m.Content == "" {
			w.Content = nil
		}
		for _, tc := range m.ToolCalls {
			var wc wireToolCall
			wc.ID, wc.Type = tc.ID, "function"
			wc.Function.Name, wc.Function.Arguments = tc.Name, tc.Arguments
			w.ToolCalls = append(w.ToolCalls, wc)
		}
		out = append(out, w)
	}
	return out
}

func (c *OpenAI) body(req Request, stream, includeUsage, useSchema bool) map[string]any {
	model := req.Model
	if model == "" {
		model = c.Model
	}
	body := map[string]any{"model": model, "messages": toWire(req.Messages), "stream": stream}
	if req.Temperature > 0 {
		body["temperature"] = req.Temperature
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if useSchema && req.JSONSchema != nil && len(req.JSONSchema.Schema) > 0 {
		js := map[string]any{"name": req.JSONSchema.Name, "schema": req.JSONSchema.Schema}
		if req.JSONSchema.Description != "" {
			js["description"] = req.JSONSchema.Description
		}
		if req.JSONSchema.Strict {
			js["strict"] = true
		}
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": js}
	} else if req.JSON || req.JSONSchema != nil {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	if stream && includeUsage {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.Parameters,
			}})
		}
		body["tools"] = tools
	}
	return body
}

// Chat 调用 /chat/completions。onDelta 非空时使用 SSE 流式。
// 自动兼容不支持 stream_options 或 json_schema 的网关，并解析推理模型的 reasoning_content。
func (c *OpenAI) Chat(ctx context.Context, req Request, onDelta func(string)) (Response, error) {
	stream := onDelta != nil
	includeUsage := stream
	useSchema := req.JSONSchema != nil && len(req.JSONSchema.Schema) > 0

	resp, err := c.post(ctx, "/chat/completions", c.body(req, stream, includeUsage, useSchema))
	if err != nil {
		var pe *ErrProvider
		if errors.As(err, &pe) && pe.Status == http.StatusBadRequest {
			lower := strings.ToLower(pe.Body)
			retry := false
			if includeUsage && (strings.Contains(lower, "stream_options") || strings.Contains(lower, "include_usage")) {
				includeUsage = false
				retry = true
			}
			if useSchema && (strings.Contains(lower, "json_schema") || strings.Contains(lower, "response_format")) {
				useSchema = false
				retry = true
			}
			if retry {
				resp, err = c.post(ctx, "/chat/completions", c.body(req, stream, includeUsage, useSchema))
			}
		}
		if err != nil {
			return Response{}, err
		}
	}
	defer resp.Body.Close()

	var out Response
	if !stream || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		out, err = decodeChat(resp.Body, req.OnReasoning)
	} else {
		reader := io.Reader(resp.Body)
		if idle := c.StreamIdleTimeout; idle > 0 {
			ir := newIdleReader(ctx, resp.Body, idle)
			defer ir.Close()
			reader = ir
		}
		out, err = decodeStream(reader, onDelta, req.OnReasoning)
	}
	if err != nil {
		return Response{}, err
	}
	// 部分兼容网关不返回 usage，用本地估算兜底，确保监控与预算始终有数
	if out.Usage.TotalTokens == 0 {
		pt := EstimateMessagesTokens(req.Messages)
		ct := EstimateTokens(out.Content) + EstimateTokens(out.Reasoning)
		for _, tc := range out.ToolCalls {
			ct += 8 + EstimateTokens(tc.Name) + EstimateTokens(tc.Arguments)
		}
		out.Usage = Usage{PromptTokens: pt, CompletionTokens: ct, TotalTokens: pt + ct}
	}
	return out, nil
}

// idleReader 在流式读取长时间无新数据时主动关闭底层响应体，避免网络半开挂死。
type idleReader struct {
	r       io.ReadCloser
	timeout time.Duration
	timer   *time.Timer
	cancel  context.CancelFunc
}

func newIdleReader(ctx context.Context, r io.ReadCloser, timeout time.Duration) *idleReader {
	ictx, cancel := context.WithCancel(ctx)
	ir := &idleReader{r: r, timeout: timeout, cancel: cancel}
	ir.timer = time.AfterFunc(timeout, func() { _ = r.Close() })
	go func() {
		<-ictx.Done()
		if ctx.Err() != nil {
			_ = r.Close()
		}
	}()
	return ir
}

func (ir *idleReader) Read(p []byte) (int, error) {
	ir.timer.Reset(ir.timeout)
	n, err := ir.r.Read(p)
	if n > 0 {
		ir.timer.Reset(ir.timeout)
	}
	return n, err
}

func (ir *idleReader) Close() error {
	ir.timer.Stop()
	ir.cancel()
	return nil
}

func decodeChat(r io.Reader, onReasoning func(string)) (Response, error) {
	var payload struct {
		Model   string `json:"model"`
		Choices []struct {
			Message      wireMessage `json:"message"`
			FinishReason string      `json:"finish_reason"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 8<<20)).Decode(&payload); err != nil {
		return Response{}, fmt.Errorf("解析模型响应失败: %w", err)
	}
	if len(payload.Choices) == 0 {
		return Response{}, errors.New("模型响应没有 choices")
	}
	ch := payload.Choices[0]
	out := Response{FinishReason: ch.FinishReason, Usage: payload.Usage, Model: payload.Model}
	if ch.Message.Content != nil {
		out.Content = *ch.Message.Content
	}
	out.Reasoning = ch.Message.ReasoningContent
	if out.Reasoning == "" {
		out.Reasoning = ch.Message.Reasoning
	}
	if out.Reasoning != "" && onReasoning != nil {
		onReasoning(out.Reasoning)
	}
	for _, tc := range ch.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	return out, validateToolCalls(out.ToolCalls)
}

// decodeStream 解析 SSE：文本增量和推理增量实时回调，工具调用按 index 拼接参数并防止网关重复下发 id/name 导致拼接损坏。
func decodeStream(r io.Reader, onDelta, onReasoning func(string)) (Response, error) {
	scanner := bufio.NewScanner(io.LimitReader(r, 16<<20))
	scanner.Buffer(make([]byte, 64*1024), 2<<20)
	type part struct {
		id, name strings.Builder
		args     strings.Builder
	}
	parts := map[int]*part{}
	var out Response
	var content, reasoning strings.Builder
	done := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			done = true
			break
		}
		var chunk struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content          string         `json:"content"`
					ReasoningContent string         `json:"reasoning_content"`
					Reasoning        string         `json:"reasoning"`
					ToolCalls        []wireToolCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Model != "" {
			out.Model = chunk.Model
		}
		if chunk.Usage != nil {
			out.Usage = *chunk.Usage
		}
		for _, ch := range chunk.Choices {
			rDelta := ch.Delta.ReasoningContent
			if rDelta == "" {
				rDelta = ch.Delta.Reasoning
			}
			if rDelta != "" {
				reasoning.WriteString(rDelta)
				if onReasoning != nil {
					onReasoning(rDelta)
				}
			}
			if ch.Delta.Content != "" {
				content.WriteString(ch.Delta.Content)
				onDelta(ch.Delta.Content)
			}
			for i, tc := range ch.Delta.ToolCalls {
				idx := i
				if tc.Index != nil {
					idx = *tc.Index
				}
				p := parts[idx]
				if p == nil {
					p = &part{}
					parts[idx] = p
				}
				// 兼容部分中转网关在每个 chunk 重复发送完整 id 或 name，避免拼出 call_1call_1
				if tc.ID != "" && p.id.String() != tc.ID {
					if p.id.Len() == 0 {
						p.id.WriteString(tc.ID)
					} else if !strings.HasPrefix(p.id.String(), tc.ID) {
						p.id.WriteString(tc.ID)
					}
				}
				if tc.Function.Name != "" && p.name.String() != tc.Function.Name {
					if p.name.Len() == 0 {
						p.name.WriteString(tc.Function.Name)
					} else if !strings.HasSuffix(p.name.String(), tc.Function.Name) {
						p.name.WriteString(tc.Function.Name)
					}
				}
				p.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != nil {
				out.FinishReason = *ch.FinishReason
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return Response{}, err
	}
	if !done && out.FinishReason == "" {
		return Response{}, errors.New("模型流式响应提前中断")
	}
	out.Content = content.String()
	out.Reasoning = reasoning.String()
	keys := make([]int, 0, len(parts))
	for k := range parts {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		p := parts[k]
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: p.id.String(), Name: p.name.String(), Arguments: p.args.String()})
	}
	if out.FinishReason == "length" && len(out.ToolCalls) > 0 {
		// 输出被截断时工具参数可能不完整，绝不执行。
		return Response{}, errors.New("模型输出超出长度上限，工具调用参数不完整")
	}
	return out, validateToolCalls(out.ToolCalls)
}

// validateToolCalls 确保参数是合法 JSON 对象；不合法的调用不会被执行。
func validateToolCalls(calls []ToolCall) error {
	for i := range calls {
		if strings.TrimSpace(calls[i].Arguments) == "" {
			calls[i].Arguments = "{}"
		}
		var obj map[string]any
		if json.Unmarshal([]byte(calls[i].Arguments), &obj) != nil || obj == nil {
			return fmt.Errorf("工具 %s 的参数不是合法 JSON", calls[i].Name)
		}
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("call_%d", i)
		}
	}
	return nil
}

// Embed 调用 /embeddings。
func (c *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, 0, len(texts))
	const batch = 64
	for start := 0; start < len(texts); start += batch {
		end := min(start+batch, len(texts))
		resp, err := c.post(ctx, "/embeddings", map[string]any{"model": c.EmbedModel, "input": texts[start:end]})
		if err != nil {
			return nil, err
		}
		var payload struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&payload)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		sort.Slice(payload.Data, func(i, j int) bool { return payload.Data[i].Index < payload.Data[j].Index })
		if len(payload.Data) != end-start {
			return nil, errors.New("向量数量与输入不一致")
		}
		for _, d := range payload.Data {
			out = append(out, normalize(d.Embedding))
		}
	}
	return out, nil
}

func (c *OpenAI) Dimension() int { return c.EmbedDim }

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
