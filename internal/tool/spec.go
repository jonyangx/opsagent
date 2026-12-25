// Package tool 是工具契约层：权限级别、失败回退策略、只读工具接口与注册表。
//
// 铁律（信任倒金字塔顶层：架构即约束）：
//   - Reader 与 Mutator 方法集不相交；Registry 只收 Reader，
//     写工具物理上进不了只读排查循环（负向编译样例②的依据）。
//   - 每个工具必须在注册期声明权限级别（Perm）与失败回退策略（Fallback），
//     缺失或非法即拒绝注册（README 红线的编译期化，替代散文规则）。
//   - Gate 按 Autonomy×Perm 二道闸裁决；PermDangerous 任何档位拒绝。
package tool

import "fmt"

// PermLevel 工具权限级别。
type PermLevel string

// 工具权限级别常量。
const (
	PermReadOnly     PermLevel = "read_only"     // 只读排查：自动循环可直接调用
	PermWriteApprove PermLevel = "write_approve" // 写：每次执行需人工审批
	PermWriteAuto    PermLevel = "write_auto"    // 写：策略门控的低风险自动执行
	PermDangerous    PermLevel = "dangerous"     // 高危：任何自治档位拒绝
)

func (p PermLevel) valid() bool {
	switch p {
	case PermReadOnly, PermWriteApprove, PermWriteAuto, PermDangerous:
		return true
	}
	return false
}

// Fallback 工具失败回退策略（注册期必填）。
type Fallback struct {
	OnError    string `yaml:"on_error" json:"on_error"` // "abort"|"skip"|"retry_then_abort"
	MaxRetries int    `yaml:"max_retries" json:"max_retries"`
}

func (f Fallback) valid() bool {
	switch f.OnError {
	case "abort", "skip", "retry_then_abort":
		return true
	}
	return false
}

// Spec 工具自描述：名称、说明、权限级别、回退策略、运行能力要求。
// 工具清单不进文档——Spec() 就是唯一清单来源（AGENTS.md 散文预算原则）。
type Spec struct {
	Name         string       `yaml:"name" json:"name"`                                     // 全局唯一，点分名如 "telemetry.query"
	Desc         string       `yaml:"desc" json:"desc"`                                     // 说明
	Perm         PermLevel    `yaml:"perm" json:"perm"`                                     // 必填
	Fallback     Fallback     `yaml:"fallback" json:"fallback"`                             // 必填
	Requirements Requirements `yaml:"requirements,omitempty" json:"requirements,omitempty"` // 可选：主机探针声明平台/内核/特权/资源上限
}

// Validate 构造期校验：权限级别与回退策略缺失或非法即 error。
func (s Spec) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("tool spec: name 必填")
	}
	if !s.Perm.valid() {
		return fmt.Errorf("tool spec %q: 非法权限级别 %q", s.Name, string(s.Perm))
	}
	if !s.Fallback.valid() {
		return fmt.Errorf("tool spec %q: 非法回退策略 %q", s.Name, s.Fallback.OnError)
	}
	if err := s.Requirements.Validate(); err != nil {
		return fmt.Errorf("tool spec %q: %w", s.Name, err)
	}
	return nil
}

// Query 只读查询：遥测/日志/链路/事件/拓扑/变更/主机观测/剖析数据。
type Query struct {
	Kind   string            `yaml:"kind" json:"kind"`     // metric|log|trace|event|topology|change|host|profile
	Target string            `yaml:"target" json:"target"` // 查询目标（指标名/服务名/探针域/profile 名等）
	Filter map[string]string `yaml:"filter" json:"filter"` // 过滤条件
}

// ValidKind 查询种类枚举校验（Parse/Validate 期即拒，红线 #9）。
// host/profile 由 2026-12-25 工具插件架构 spec §3 扩展（D21 评审项落地）：
// telemetry 数据源对二者显式报"无数据源"（诚实失败），只有主机工具消费。
func (q Query) ValidKind() bool {
	switch q.Kind {
	case "metric", "log", "trace", "event", "topology", "change", "host", "profile":
		return true
	}
	return false
}
