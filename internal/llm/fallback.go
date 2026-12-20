package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// FallbackChatModel 按优先级依次尝试多个对话模型：
// 当主模型遇到 429 限流、5xx 服务异常、超时或网络故障时自动故障转移到备用模型；
// 认证错误（401/403）或参数错误（400）不会静默掩盖，除非标记为允许任意错误切换。
type FallbackChatModel struct {
	Models []ChatModel
	// FallbackOnAllErrors 为 true 时，任意非上下文取消错误都触发降级。
	FallbackOnAllErrors bool
}

// NewFallback 创建多模型故障转移链，自动忽略 nil 项。
func NewFallback(models ...ChatModel) *FallbackChatModel {
	var list []ChatModel
	for _, m := range models {
		if m != nil {
			list = append(list, m)
		}
	}
	return &FallbackChatModel{Models: list}
}

// Primary 返回主模型，供 IsMockModel 等检查器解包。
func (f *FallbackChatModel) Primary() ChatModel {
	if len(f.Models) == 0 {
		return nil
	}
	return f.Models[0]
}

func (f *FallbackChatModel) Name() string {
	if len(f.Models) == 0 {
		return "fallback:empty"
	}
	if len(f.Models) == 1 {
		return f.Models[0].Name()
	}
	return f.Models[0].Name() + "+fallback"
}

func (f *FallbackChatModel) Chat(ctx context.Context, req Request, onDelta func(string)) (Response, error) {
	if len(f.Models) == 0 {
		return Response{}, errors.New("没有可用的对话模型")
	}
	var lastErr error
	for i, m := range f.Models {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		// 如果已经流式吐出过内容，不能中途静默切换模型导致内容拼接错乱
		emitted := false
		var wrappedDelta func(string)
		if onDelta != nil {
			wrappedDelta = func(d string) {
				emitted = true
				onDelta(d)
			}
		}
		resp, err := m.Chat(ctx, req, wrappedDelta)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if emitted || errors.Is(ctx.Err(), context.Canceled) || i == len(f.Models)-1 {
			return Response{}, err
		}
		if !f.FallbackOnAllErrors && !isRetriableProviderError(err) {
			return Response{}, err
		}
		slog.Warn("主模型调用失败，自动切换备用模型", "from", m.Name(), "to", f.Models[i+1].Name(), "err", err)
	}
	return Response{}, lastErr
}

func isRetriableProviderError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pe *ErrProvider
	if errors.As(err, &pe) {
		return pe.Status == 408 || pe.Status == 429 || pe.Status >= 500
	}
	// 网络错误、流提前中断等视为可故障转移
	return true
}

// CompleteJSON 请求模型输出结构化 JSON 并解析为 T。
// 自动剥离 Markdown 代码块并提取 JSON；若首次输出无法解析，会把错误提示发回模型重试一次。
func CompleteJSON[T any](ctx context.Context, model ChatModel, req Request) (T, Response, error) {
	var zero T
	req.JSON = true
	resp, err := model.Chat(ctx, req, nil)
	if err != nil {
		return zero, resp, err
	}
	if v, perr := decodeJSONPayload[T](resp.Content); perr == nil {
		return v, resp, nil
	} else {
		// 带解析错误重试一次，让模型自行修正格式
		retryMsgs := append(append([]Message(nil), req.Messages...),
			Message{Role: "assistant", Content: resp.Content},
			Message{Role: "user", Content: fmt.Sprintf("你刚才的回复不是合法 JSON（错误：%v）。请只输出一个合法 JSON，不要包含解释或 Markdown 标记。", perr)},
		)
		retryReq := req
		retryReq.Messages = retryMsgs
		retryReq.Temperature = 0
		resp2, err2 := model.Chat(ctx, retryReq, nil)
		if err2 != nil {
			return zero, resp, fmt.Errorf("结构化输出解析失败（重试也失败）: %w", err2)
		}
		resp2.Usage.PromptTokens += resp.Usage.PromptTokens
		resp2.Usage.CompletionTokens += resp.Usage.CompletionTokens
		resp2.Usage.TotalTokens += resp.Usage.TotalTokens
		v2, perr2 := decodeJSONPayload[T](resp2.Content)
		if perr2 != nil {
			return zero, resp2, fmt.Errorf("结构化输出解析失败: %w", perr2)
		}
		return v2, resp2, nil
	}
}

func decodeJSONPayload[T any](raw string) (T, error) {
	var out T
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	if err := json.Unmarshal([]byte(s), &out); err == nil {
		return out, nil
	}
	// 兜底提取最外层 {...} 或 [...]
	for _, pair := range [][2]string{{"{", "}"}, {"[", "]"}} {
		if i := strings.Index(s, pair[0]); i >= 0 {
			if j := strings.LastIndex(s, pair[1]); j > i {
				if err := json.Unmarshal([]byte(s[i:j+1]), &out); err == nil {
					return out, nil
				}
			}
		}
	}
	return out, errors.New("未找到可解析的 JSON 内容")
}
