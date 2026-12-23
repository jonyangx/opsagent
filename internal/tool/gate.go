package tool

import "fmt"

// Autonomy 自治档位（README 三原则：最小化默认全关——骨架期唯一开启 investigate）。
type Autonomy string

// 自治档位常量（README 三原则：骨架期唯一开启 investigate）。
const (
	AutonomyInvestigate Autonomy = "investigate" // 只读排查（骨架期默认且唯一开启）
	AutonomyCopilot     Autonomy = "copilot"     // 写操作逐次人工审批
	AutonomyAutopilot   Autonomy = "autopilot"   // 低风险白名单自动执行
)

// Gate 自治×权限二道闸。调用期防御（注册期类型隔离之外的第二层）；
// 每次拒绝必须产生 store gate_deny 审计事件，拒绝行为与结论同等可复核。
type Gate struct {
	autonomy Autonomy
}

// NewGate 构造裁决门。
func NewGate(a Autonomy) *Gate { return &Gate{autonomy: a} }

// Autonomy 返回当前档位。
func (g *Gate) Autonomy() Autonomy { return g.autonomy }

// Allow 裁决：PermDangerous 任何档位拒绝；investigate 只放行只读。
// 返回 nil 表示放行；非 nil 为拒绝原因（引擎转 gate_deny 审计事件）。
func (g *Gate) Allow(level PermLevel) error {
	if level == PermDangerous {
		return fmt.Errorf("gate: dangerous 级别任何自治档位拒绝（%s）", g.autonomy)
	}
	switch g.autonomy {
	case AutonomyInvestigate:
		if level != PermReadOnly {
			return fmt.Errorf("gate: investigate 档位拒绝 %s 级别", level)
		}
	case AutonomyCopilot:
		if level != PermReadOnly && level != PermWriteApprove {
			return fmt.Errorf("gate: copilot 档位拒绝 %s 级别", level)
		}
	case AutonomyAutopilot:
		// read_only / write_approve / write_auto 放行；dangerous 已在上方恒拒
	default:
		return fmt.Errorf("gate: 未知自治档位 %q", string(g.autonomy))
	}
	return nil
}
