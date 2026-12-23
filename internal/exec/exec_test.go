package exec

import (
	"encoding/json"
	"testing"
)

// 架构不变量⑪：骨架期审批桩显式拒绝（绝不允许假成功——评审风险 #3）。
func TestStubApproverExplicitlyRejects(t *testing.T) {
	a, err := StubApprover().Request("plan-1", "hash-1", "preview")
	if err == nil {
		t.Fatal("骨架期审批桩必须返回错误")
	}
	if a.Valid() {
		t.Fatal("桩签发的 Approval 不得有效")
	}
	if err != ErrNotImplemented {
		t.Fatalf("桩错误必须是显式 ErrNotImplemented，实得 %v", err)
	}
}

// Approval 零值安全：Valid 恒 false，PlanHash 空串（不泄露形状）。
func TestApprovalZeroValue(t *testing.T) {
	var a Approval
	if a.Valid() || a.PlanHash() != "" {
		t.Fatal("零值 Approval 必须无效且不泄哈希")
	}
	r := Receipt{ApprovalID: "x"}
	b, _ := json.Marshal(r)
	if string(b) == "" {
		t.Fatal("Receipt 应可序列化")
	}
}

// 审计访问器形状：骨架期桩签发值为零值（不泄露任何伪审批信息）。
func TestApprovalAuditAccessors(t *testing.T) {
	a, _ := StubApprover().Request("plan-1", "hash-1", "preview")
	if a.ID() != "" || a.Approver() != "" || a.PlanHash() != "" || !a.At().IsZero() {
		t.Fatal("桩签发的 Approval 各访问器必须为零值")
	}
}
