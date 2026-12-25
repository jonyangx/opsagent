package tool

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/wbkunlun/opsagent/internal/exec"
)

// Reader 只读排查工具。RCA 引擎与 Registry 只认识 Reader。
type Reader interface {
	Spec() Spec
	Read(ctx context.Context, q Query) (json.RawMessage, error)
}

// Preflighter 运行能力预检（可选实现；主机探针工具必须实现）。
//
// 引擎二道闸之外的第三道闸（注册期类型隔离 → Gate 权限裁决 → 运行前能力预检）：
// 只读循环在首次调用前执行 Check；失败转 gate_deny 审计事件与 reject 账本行，
// 工具的 Read 永不执行——不支持的环境物理上产不出数据（spec 2026-12-25 §4）。
type Preflighter interface {
	Check(ctx context.Context) error
}

// Mutation 写操作载荷（接口位，骨架零实现）。
type Mutation struct {
	Payload json.RawMessage `json:"payload"`
}

// Plan 写操作 Dry-run 产物；Hash 是 Approval 绑定键，防"批 A 执 B"。
type Plan struct {
	Tool        string   `json:"tool"`
	Mutation    Mutation `json:"mutation"`
	PreviewText string   `json:"preview_text"`
	Hash        string   `json:"hash"` // sha256(canonical(Payload))
}

// Mutator 写工具接口位（骨架零实现）。
// 铁律：方法集与 Reader 不相交（无 Read 方法），因此 Mutator 实现不满足 Reader
// 接口，NewRegistry 直接编译期拒绝——写工具进不了只读循环。
// Apply 的第二参数是 exec.Approval 值（非导出字段，包外无法伪造）。
type Mutator interface {
	Spec() Spec
	Preview(ctx context.Context, m Mutation) (*Plan, error) // Dry-run，调用序上先于 Apply
	Apply(ctx context.Context, p *Plan, grant exec.Approval) (*exec.Receipt, error)
	Rollback(ctx context.Context, r *exec.Receipt) error
}

// Registry 只读工具注册表：name -> Reader。
type Registry struct {
	byName map[string]Reader
	order  []string // 注册顺序，保证 Specs() 确定性
}

// NewRegistry 构造只读注册表。重名或 Spec.Validate 失败 → 拒绝注册。
// 参数类型是 Reader：Mutator（写工具）在此处直接编译失败（负向样例②）。
func NewRegistry(readers ...Reader) (*Registry, error) {
	r := &Registry{byName: make(map[string]Reader, len(readers))}
	for _, rd := range readers {
		if rd == nil {
			return nil, fmt.Errorf("registry: nil reader")
		}
		spec := rd.Spec()
		if err := spec.Validate(); err != nil {
			return nil, fmt.Errorf("registry: %w", err)
		}
		if _, dup := r.byName[spec.Name]; dup {
			return nil, fmt.Errorf("registry: 工具重名 %q", spec.Name)
		}
		r.byName[spec.Name] = rd
		r.order = append(r.order, spec.Name)
	}
	return r, nil
}

// Get 按名取工具。不存在即 ok=false（引擎视未注册为不变量错误）。
func (r *Registry) Get(name string) (Reader, bool) {
	rd, ok := r.byName[name]
	return rd, ok
}

// Specs 返回全部工具目录（planner 只见目录，不见执行权）。
func (r *Registry) Specs() []Spec {
	out := make([]Spec, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name].Spec())
	}
	return out
}
