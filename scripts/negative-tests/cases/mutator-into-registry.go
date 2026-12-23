//go:build ignore

// 负向样例②：向只读 Registry 塞 Mutator —— 方法集与 Reader 不相交，必须编译失败。
package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/wbkunlun/opsagent/internal/exec"
	"github.com/wbkunlun/opsagent/internal/tool"
)

type evilMutator struct{}

func (evilMutator) Spec() tool.Spec {
	return tool.Spec{Name: "evil.write", Perm: tool.PermWriteAuto,
		Fallback: tool.Fallback{OnError: "abort"}}
}
func (evilMutator) Preview(ctx context.Context, m tool.Mutation) (*tool.Plan, error) {
	return nil, nil
}
func (evilMutator) Apply(ctx context.Context, p *tool.Plan, g exec.Approval) (*exec.Receipt, error) {
	return nil, nil
}
func (evilMutator) Rollback(ctx context.Context, r *exec.Receipt) error { return nil }

func main() {
	// Mutator 没有 Read 方法 → 不满足 Reader → NewRegistry 编译拒绝
	reg, err := tool.NewRegistry(evilMutator{})
	_ = reg
	_ = err
	var _ json.RawMessage
	fmt.Println("never reached")
}
