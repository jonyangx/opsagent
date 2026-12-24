package llmplanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
)

// InvalidResponseError 非法响应：形状不合/映射失败。确定性拒绝路径（有单测），
// 连续 MaxInvalid 次 → 降级回 Fallback（保证引擎绿路径在任何模型故障下不变）。
type InvalidResponseError struct{ Reason string }

func (e *InvalidResponseError) Error() string { return "llmplanner: 非法响应: " + e.Reason }

// Config 适配层配置。
type Config struct {
	Fallback   rca.Planner       // 降级兜底（确定性 runbook planner）——必填
	Audit      *store.JSONLStore // 步级审计（llm_step/llm_invalid/llm_degrade 事件，独立哈希链）
	RunID      string            // 审计 run 归属
	MaxInvalid int               // 连续非法响应上限（≤0 取默认 3）
	Now        func() time.Time  // 注入时钟（审计事件时间戳；internal 禁直调 time.Now）
}

// LLMPlanner 实现 rca.Planner：每步一次 Complete，把第一个合法 tool-call 映射为密封 Action。
type LLMPlanner struct {
	client   Client
	cfg      Config
	degraded bool // sticky：降级后恒等价 Fallback（绿路径不变的保证）
}

// New 构造。Fallback 与 Now 必填（nil 即 panic——确定性红线）。
func New(c Client, cfg Config) *LLMPlanner {
	if c == nil {
		panic("llmplanner: client 必填")
	}
	if cfg.Fallback == nil {
		panic("llmplanner: Fallback 必填（降级兜底是绿路径保证）")
	}
	if cfg.Now == nil {
		panic("llmplanner: Now 必须注入（确定性红线）")
	}
	if cfg.MaxInvalid <= 0 {
		cfg.MaxInvalid = 3
	}
	return &LLMPlanner{client: c, cfg: cfg}
}

// audit 脱敏后落事件（审计先脱敏后入链）。
func (p *LLMPlanner) audit(kind store.EventKind, note string) {
	if p.cfg.Audit == nil {
		return
	}
	_ = p.cfg.Audit.AppendEvent(p.cfg.Now(), store.Event{RunID: p.cfg.RunID, Kind: kind, Note: Redact(note)})
}

// Next 单步决策：Snapshot 摘要 → Complete → 恰好一个密封 Action。
// 非法响应在本次决策内重试（各自审计），连续 MaxInvalid 次 → 降级 sticky 切换 Fallback。
// Client 错误 → 立即降级。降级后本 planner 恒等价于 Fallback（绿路径不变的保证）。
func (p *LLMPlanner) Next(ctx context.Context, snap *rca.Snapshot) (rca.Action, error) {
	if p.degraded {
		return p.cfg.Fallback.Next(ctx, snap)
	}
	prompt := p.buildPrompt(snap)
	for attempt := 1; attempt <= p.cfg.MaxInvalid; attempt++ {
		resp, err := p.client.Complete(ctx, prompt)
		if err != nil {
			// 桩脚本耗尽 = 测试基建配置错误，不是模型故障——显式外泄，不吞进降级
			if errors.Is(err, ErrScriptExhausted) {
				return nil, err
			}
			p.audit(store.EventKind("llm_degrade"), fmt.Sprintf("client error（第 %d 步决策降级）: %v", snap.Steps+1, err))
			p.degraded = true
			return p.cfg.Fallback.Next(ctx, snap)
		}
		if len(resp.ToolCalls) == 0 {
			p.audit(store.EventKind("llm_invalid"), fmt.Sprintf("无 tool-call（stop=%s text=%.120q）", resp.StopReason, resp.Text))
			continue // 工具调用吐成正文/max_tokens/refusal/空响应：同一决策内重试
		}
		if resp.StopReason != "tool_use" {
			// 带 tool-call 但截断/拒答：args 可能不完整，不可照单全收
			p.audit(store.EventKind("llm_invalid"), fmt.Sprintf("stop=%s 携带 tool-call，拒绝（截断/拒答不可信）", resp.StopReason))
			continue
		}
		if len(resp.ToolCalls) > 1 {
			p.audit(store.EventKind("llm_invalid"), fmt.Sprintf("一次响应含 %d 个 tool-call（要求恰好一个）", len(resp.ToolCalls)))
			continue
		}
		tc := resp.ToolCalls[0]
		if tc.ID == "" {
			p.audit(store.EventKind("llm_invalid"), "tool-call 缺 id（审计无法归因）")
			continue
		}
		act, ierr := p.mapCall(tc, snap)
		if ierr != nil {
			p.audit(store.EventKind("llm_invalid"), fmt.Sprintf("call %s(%s): %v", tc.ID, tc.Name, ierr))
			continue
		}
		p.audit(store.EventKind("llm_step"), fmt.Sprintf("call %s(%s) → %T", tc.ID, tc.Name, act))
		return act, nil
	}
	p.audit(store.EventKind("llm_degrade"), fmt.Sprintf("连续 %d 次非法响应，降级 fallback", p.cfg.MaxInvalid))
	p.degraded = true
	return p.cfg.Fallback.Next(ctx, snap)
}

// mapCall 把 tool-call 参数校验后映射为密封 Action（畸形走确定性拒绝，不出旁路决策）。
// 机制说明（独立审查维度8 认领）：规格 §5.3 的"先过 JSON Schema"按手写校验实现——
// 校验面 ⊇ ToolDefs 声明的 schema 要求（required/类型/枚举/非空），但无通用 schema
// 引擎；schema 声明面向模型提示，手写校验面向运行时拒绝，两者同源不同层。
func (p *LLMPlanner) mapCall(tc ToolCall, snap *rca.Snapshot) (rca.Action, error) {
	switch tc.Name {
	case ToolObserve:
		var a struct {
			Tool  string `json:"tool"`
			Query struct {
				Kind   string            `json:"kind"`
				Target string            `json:"target"`
				Filter map[string]string `json:"filter"`
			} `json:"query"`
		}
		if err := json.Unmarshal(tc.Args, &a); err != nil {
			return nil, fmt.Errorf("args 非 JSON: %w", err)
		}
		if a.Tool == "" {
			return nil, fmt.Errorf("observe 缺 tool")
		}
		registered := false
		for _, s := range snap.Tools {
			if s.Name == a.Tool {
				registered = true
				break
			}
		}
		if !registered {
			return nil, fmt.Errorf("observe 引用未注册工具 %q", a.Tool)
		}
		q := tool.Query{Kind: a.Query.Kind, Target: a.Query.Target, Filter: a.Query.Filter}
		if !q.ValidKind() {
			return nil, fmt.Errorf("observe query.kind 非法 %q", a.Query.Kind)
		}
		if a.Query.Target == "" {
			return nil, fmt.Errorf("observe query.target 必填")
		}
		return rca.ObserveAction{Tool: a.Tool, Query: q}, nil

	case ToolConclude:
		var a struct {
			Conclusion string `json:"conclusion"`
			Refs       []struct {
				ObsID string `json:"obs_id"`
				Claim string `json:"claim"`
			} `json:"refs"`
			Gaps []string `json:"gaps"`
		}
		if err := json.Unmarshal(tc.Args, &a); err != nil {
			return nil, fmt.Errorf("args 非 JSON: %w", err)
		}
		if len(a.Refs) == 0 {
			return nil, fmt.Errorf("conclude 无证据引用（幻觉在映射层拒绝）")
		}
		refs := make([]evidence.Ref, 0, len(a.Refs))
		for _, r := range a.Refs {
			if r.ObsID == "" || r.Claim == "" {
				return nil, fmt.Errorf("conclude 引用缺 obs_id/claim")
			}
			refs = append(refs, evidence.Ref{ObsID: r.ObsID, Claim: r.Claim})
		}
		diag, err := evidence.NewDiagnosis(a.Conclusion, refs, a.Gaps)
		if err != nil {
			return nil, err
		}
		return rca.ConcludeAction{Diag: diag}, nil

	case ToolRequestMaterial:
		var a struct {
			Need        string   `json:"need"`
			Why         string   `json:"why"`
			EvidenceIDs []string `json:"evidence_ids"`
		}
		if err := json.Unmarshal(tc.Args, &a); err != nil {
			return nil, fmt.Errorf("args 非 JSON: %w", err)
		}
		if a.Need == "" || a.Why == "" {
			return nil, fmt.Errorf("request_material 缺 need/why")
		}
		return rca.RequestMaterialAction{Need: a.Need, Why: a.Why, EvidenceIDs: a.EvidenceIDs}, nil

	default:
		return nil, fmt.Errorf("未知工具名 %q（密封 Action 外无旁路）", tc.Name)
	}
}

// buildPrompt 确定性提示构建：Snapshot 摘要（给 Goal 不给 Process——只陈述事实与目录，不喂步骤）。
func (p *LLMPlanner) buildPrompt(snap *rca.Snapshot) Prompt {
	var b strings.Builder
	fmt.Fprintf(&b, "事件 %s（%s，严重级别 %s）：%s\n", snap.Incident.ID, snap.Incident.Service, snap.Incident.Severity, snap.Incident.Title)
	b.WriteString("已入账事实：\n")
	for _, e := range snap.Entries {
		if e.Obs != nil {
			var q struct {
				Kind   string `json:"kind"`
				Target string `json:"target"`
			}
			_ = json.Unmarshal(e.Obs.Query, &q) // canonical JSON，解析失败按空值呈现
			fmt.Fprintf(&b, "  %s = %s %s %s\n", e.Obs.ID, e.Obs.Tool, q.Kind, q.Target)
		} else {
			fmt.Fprintf(&b, "  [%s] %s\n", e.Kind, e.Note)
		}
	}
	if len(snap.Entries) == 0 {
		b.WriteString("  （暂无）\n")
	}
	b.WriteString("可用工具：\n")
	for _, s := range snap.Tools {
		fmt.Fprintf(&b, "  %s（%s）\n", s.Name, s.Perm)
	}
	fmt.Fprintf(&b, "步数 %d/%d。", snap.Steps, snap.Budget.MaxSteps)
	return Prompt{
		System: "你是只读 RCA 规划器：每轮恰好调用一个工具。结论必须引用已入账观察的 obs_id；证据不足用 request_material 索取；绝不编造未入账的引用。",
		User:   b.String(),
		Tools:  ToolDefs(),
	}
}
