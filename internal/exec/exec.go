// Package exec 是写操作接口位（骨架零实现）。
//
// 形状实验性声明：接入真实审批（企微/OA）时允许破坏性修改。
// 铁律：Approval 字段全部非导出——包外无法构造伪造审批（负向编译样例①），
// 只能由 Approver 实现签发；骨架期的 Approver 桩必须返回显式未实现错误，
// 绝不允许返回常量 Approval 假成功。
//
// 注意：本包不 import 仓内其他包（保持类型位独立，避免循环依赖）；
// tool.Mutator.Apply 的 grant 参数引用本包 Approval。
package exec

import (
	"encoding/json"
	"errors"
	"time"
)

// ErrNotImplemented 骨架期写路径统一显式未实现错误。
var ErrNotImplemented = errors.New("exec: 写路径未实现（骨架期显式占位）")

// Approval 人工审批凭证：非导出字段，包外不可构造，只能由 Approver 签发。
type Approval struct {
	id       string    // 审批记录 id，审计可回溯
	approver string    // 审批人标识
	planHash string    // 与被批 Plan.Hash 绑定，防"批 A 执 B"
	at       time.Time // 签发时间
}

// Valid 审批凭证有效性（骨架期恒 false：无签发方）。
func (a Approval) Valid() bool { return false }

// ID 返回审批记录 id（审计只读访问）。
func (a Approval) ID() string { return a.id }

// Approver 返回审批人标识（审计只读访问）。
func (a Approval) Approver() string { return a.approver }

// At 返回签发时间（审计只读访问）。
func (a Approval) At() time.Time { return a.at }

// PlanHash 返回绑定的计划哈希（只读访问）。
func (a Approval) PlanHash() string { return a.planHash }

// Approver 人工审批接口（企微/OA 实现留位）。
type Approver interface {
	Request(_ string, planHash, preview string) (Approval, error)
}

// stubApprover 骨架期桩：显式拒绝，绝不假成功。
type stubApprover struct{}

func (stubApprover) Request(_ string, _, _ string) (Approval, error) {
	return Approval{}, ErrNotImplemented
}

// StubApprover 返回骨架期审批桩（显式未实现）。
func StubApprover() Approver { return stubApprover{} }

// Receipt 执行回执：回滚所需最小信息。
type Receipt struct {
	ApprovalID string          `json:"approval_id"`
	At         time.Time       `json:"at"`
	Undo       json.RawMessage `json:"undo"` // 回滚所需最小信息
}
