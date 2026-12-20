// Package llm 定义与大模型交互的统一接口。
//
// 设计沿用 Server-Planel 内置 AI 助手的做法：所有模型都按 OpenAI Chat Completions
// 协议对接（OpenAI / DeepSeek / 通义千问 DashScope / Moonshot / 本地 Ollama 等都兼容），
// 工具调用使用原生 function calling，回答支持 SSE 流式输出与推理过程（reasoning_content）。
// 没有 API Key 时使用 Mock 模型，便于离线演示与 CI 评测。
package llm

import "context"

// Message 是一条对话消息。
type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall 是模型发起的一次函数调用。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON 对象字符串
}

// ToolSpec 描述一个可供模型调用的工具（JSON Schema 参数）。
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// JSONSchema 定义结构化输出（response_format.type = json_schema）的约束。
type JSONSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Schema      map[string]any `json:"schema"`
	Strict      bool           `json:"strict,omitempty"`
}

// Request 是一次对话补全请求。
type Request struct {
	Model       string
	Messages    []Message
	Tools       []ToolSpec
	Temperature float64
	MaxTokens   int
	// JSON 要求模型输出 JSON 对象（response_format=json_object）。
	JSON bool
	// JSONSchema 要求模型按指定 JSON Schema 输出；若网关不支持，会自动降级到 json_object。
	JSONSchema *JSONSchema
	// OnReasoning 在推理模型（DeepSeek-R1 / QwQ / o-series 等）流式输出思考过程时回调。
	OnReasoning func(string)
}

// Usage 是 token 用量。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Response 是一次补全的结果。
type Response struct {
	Content      string     `json:"content"`
	Reasoning    string     `json:"reasoning,omitempty"`
	ToolCalls    []ToolCall `json:"tool_calls,omitempty"`
	FinishReason string     `json:"finish_reason"`
	Usage        Usage      `json:"usage"`
	Model        string     `json:"model"`
}

// ChatModel 是对话模型。onDelta 非空时以流式方式逐段回调回答文本。
type ChatModel interface {
	Chat(ctx context.Context, req Request, onDelta func(string)) (Response, error)
	Name() string
}

// Embedder 把文本转成向量，用于 RAG 检索。
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimension() int
	Name() string
}
