// Package llmplanner 是 rca.Planner 的模型适配层：模型 tool-call → 密封 Action。
//
// 反框架化边界（选型决策 docs/specs/2026-12-23-llm-planner-research.md）：
//   - 模型无执行权——主循环/预算/Gate 由引擎 Session 持有，本包只做单步决策
//     （Next(ctx, *Snapshot) → 恰好一个密封 Action）。
//   - Client 是唯一模型接触面：真实现（网关 SDK 薄客户端）与测试桩（StubClient）
//     同构；PoC 阶段本包零模型 SDK（scripts/check_deps.sh 断言；真客户端接入单
//     落地时该断言改为白名单制）。
//   - 依赖边界：引擎包（rca/evidence/eval）不得 import 本包——模型只活在适配包；
//     **评测 harness 是唯一的组合根例外**（装配 stub planner，harness.go import 本包
//     是架构内行为）。两条边界都由 scripts/check_deps.sh 机器断言：SDK 断言覆盖
//     全仓（含 harness）；import 方向断言覆盖 rca/evidence/eval（harness 例外）。
//   - 每步审计：请求摘要/响应/映射结果/拒绝原因落 store 审计流（先脱敏后入链，
//     哈希链覆盖 Note）。
//   - 确定性：判绿零网络零真模型——评测全走 StubClient 固定脚本；真模型只跑
//     不设门禁的冒烟。
//
// 真客户端接入单必须携带（规格 §5.5，PoC 未实现、显式留待）：
//   - 每步调用超时 ≤150s（对齐行内网关共享客户端上限）与最大模型轮数
//   - stop_reason 语义处理（refusal/max_tokens 即使携带 tool-call 也须拒绝）
//   - 网关错误的结构化脱敏（Redact 现为 best-effort 正则，空格分隔值是已知盲区）
package llmplanner

import (
	"context"
	"encoding/json"
	"regexp"
)

// ToolDef 发给模型的工具目录声明（schema 锁死三个密封 Action）。
type ToolDef struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Schema map[string]any `json:"parameters,omitempty"` // JSON Schema 形状（声明用）
}

// Prompt 一次模型请求（与真客户端同构的窄接口入参）。
type Prompt struct {
	System string    `json:"system"`
	User   string    `json:"user"`
	Tools  []ToolDef `json:"tools"`
}

// ToolCall 模型产出的工具调用。
type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Response 模型响应。
type Response struct {
	Text       string     `json:"text"`
	ToolCalls  []ToolCall `json:"tool_calls"`
	StopReason string     `json:"stop_reason"` // tool_use | end_turn | max_tokens | refusal
}

// Client 唯一模型接触面。真实现（env 注入网关端点的薄客户端）与 StubClient 同构。
type Client interface {
	Complete(ctx context.Context, p Prompt) (Response, error)
}

// toolCallNames 密封 Action 的 wire 名（顺序即引擎合法产出集）。
const (
	ToolObserve         = "observe"
	ToolConclude        = "conclude"
	ToolRequestMaterial = "request_material"
)

// ToolDefs 三个密封 Action 的声明（唯一事实源，不进文档）。
func ToolDefs() []ToolDef {
	return []ToolDef{
		{Name: ToolObserve, Desc: "发起一次只读观察", Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tool":  map[string]any{"type": "string"},
				"query": map[string]any{"type": "object"},
			},
			"required": []string{"tool", "query"},
		}},
		{Name: ToolConclude, Desc: "给出引用已入账证据的结论", Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"conclusion": map[string]any{"type": "string"},
				"refs":       map[string]any{"type": "array", "minItems": 1},
				"gaps":       map[string]any{"type": "array"},
			},
			"required": []string{"conclusion", "refs"},
		}},
		{Name: ToolRequestMaterial, Desc: "向人索取资料（留痕不投递）", Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"need": map[string]any{"type": "string"},
				"why":  map[string]any{"type": "string"},
			},
			"required": []string{"need", "why"},
		}},
	}
}

var sensitiveRe = regexp.MustCompile(
	`(?i)\b(api[_-]?key|token|secret|password|authorization|credential)["']?\s*[:=]\s*("(?:[^"]*)"|'(?:[^']*)'|(?:bearer\s+)?\S+)`)

// Redact 敏感键脱敏。审计先脱敏后入链（哈希链覆盖 Note，入链即不可改）。
func Redact(s string) string {
	return sensitiveRe.ReplaceAllString(s, `$1=REDACTED`)
}
