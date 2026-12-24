package llmplanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"gopkg.in/yaml.v3"
)

// ErrScriptExhausted 桩脚本耗尽：固定响应序列已用完仍被请求。
var ErrScriptExhausted = errors.New("llmplanner: stub 脚本响应已耗尽")

// StubClient 脚本化假模型：按 YAML 固定序列吐响应，与真 Client 同构。
// 评测确定性三件套的模型侧——判绿零网络零真模型；响应顺序即行为契约。
type StubClient struct {
	mu        sync.Mutex
	responses []Response
	cursor    int
}

// stubCallYAML 单个工具调用的脚本形态。
type stubCallYAML struct {
	ID   string         `yaml:"id"`
	Name string         `yaml:"name"`
	Args map[string]any `yaml:"args"`
}

// stubResponseYAML 单个响应的脚本形态。
type stubResponseYAML struct {
	Text       string         `yaml:"text"`
	StopReason string         `yaml:"stop_reason"`
	ToolCalls  []stubCallYAML `yaml:"tool_calls"`
	Error      string         `yaml:"error"` // 非空 = 该次 Complete 直接返回错误（降级路径用）
}

type scriptYAML struct {
	Responses []stubResponseYAML `yaml:"responses"`
}

// NewStubClient 从 YAML 脚本加载桩。脚本形态见 testdata/。
func NewStubClient(path string) (*StubClient, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("llmplanner: 读桩脚本 %s: %w", path, err)
	}
	var sc scriptYAML
	if err := yaml.Unmarshal(data, &sc); err != nil {
		return nil, fmt.Errorf("llmplanner: 桩脚本 %s YAML 非法: %w", path, err)
	}
	if len(sc.Responses) == 0 {
		return nil, fmt.Errorf("llmplanner: 桩脚本 %s 无响应", path)
	}
	out := make([]Response, 0, len(sc.Responses))
	for i, r := range sc.Responses {
		resp := Response{Text: r.Text, StopReason: r.StopReason}
		if r.Error != "" {
			// 用 error 槽承载：Complete 命中该槽即返回错误（模拟网络/超时）
			resp.StopReason = "error:" + r.Error
		}
		for _, c := range r.ToolCalls {
			args := json.RawMessage("{}")
			if c.Args != nil {
				b, merr := json.Marshal(c.Args)
				if merr != nil {
					return nil, fmt.Errorf("llmplanner: 桩脚本 %s 响应[%d] args 序列化失败: %w", path, i, merr)
				}
				args = b
			}
			resp.ToolCalls = append(resp.ToolCalls, ToolCall{ID: c.ID, Name: c.Name, Args: args})
		}
		out = append(out, resp)
	}
	return &StubClient{responses: out}, nil
}

// Complete 按序弹出固定响应；耗尽即 ErrScriptExhausted（诚实失败，不循环复播）。
func (s *StubClient) Complete(_ context.Context, _ Prompt) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cursor >= len(s.responses) {
		return Response{}, ErrScriptExhausted
	}
	r := s.responses[s.cursor]
	s.cursor++
	if len(r.StopReason) > 6 && r.StopReason[:6] == "error:" {
		return Response{}, errors.New(r.StopReason[6:])
	}
	return r, nil
}

// Remaining 剩余响应数（测试断言用：一次 Next 内部重试会消耗多个槽位）。
func (s *StubClient) Remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.responses) - s.cursor
}
