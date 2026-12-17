package llm

import (
	"context"
	"sync"
)

// Switch 包装一个对话模型，可以在运行中整体替换（管理员在界面里改了模型配置后不用重启）。
// 已经开始的请求继续用旧模型完成。
type Switch struct {
	mu sync.RWMutex
	m  ChatModel
}

// NewSwitch 创建 Switch。
func NewSwitch(m ChatModel) *Switch { return &Switch{m: m} }

// Set 替换模型。
func (s *Switch) Set(m ChatModel) {
	s.mu.Lock()
	s.m = m
	s.mu.Unlock()
}

// Current 返回当前模型。
func (s *Switch) Current() ChatModel {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m
}

func (s *Switch) Chat(ctx context.Context, req Request, onDelta func(string)) (Response, error) {
	return s.Current().Chat(ctx, req, onDelta)
}

func (s *Switch) Name() string { return s.Current().Name() }
