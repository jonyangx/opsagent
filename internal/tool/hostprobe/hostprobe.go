// Package hostprobe 是主机级探针工具框架（spec 2026-12-25 工具插件架构 §4）。
//
// 「插件」= 进程内、编译期注册的模块化工具：每个探针是自包含类型，实现统一
// Probe 接口（Spec/Check/Collect），经 NewRegistry 注册期校验入册。不引入
// .so 动态加载——单二进制 + 供应链红线（spec §10「明确不做」）。
//
// 不变量（各有测试钉死）：
//  1. 预检未过的 Probe 物理上产不出数据：Reader.Check 失败被缓存，
//     Read 直接返回显式错误，Collect 永不执行。
//  2. Check 全生命周期恰好一次（结果缓存）——预检可能有内核态副作用
//     （读 /proc、校验 BTF），不做重复探测。
//  3. Probe 与 Probe 之间零 import：探针数据经证据账本/文件交接，不直连
//     （scripts/check_deps.sh 断言④强制）。
//
// 权限模型：主机探针一律 PermReadOnly（语义只读，spec §7 D20 方案 A）；
// 平台/内核/特权/资源上限声明在 Spec.Requirements，运行前经 tool.Preflighter
// 预检（rca Session 执行，失败转 gate_deny 审计事件）。
package hostprobe

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// Probe 主机探针：自描述 + 运行能力预检 + 采集。
// Check 是运行前预检（平台/内核/capability/依赖/数据可用性），失败返回显式
// 错误；Collect 在 Check 通过后才可能被调用。
type Probe interface {
	Spec() tool.Spec
	Check(ctx context.Context) error
	Collect(ctx context.Context, q tool.Query) (json.RawMessage, error)
}

// Registry 主机探针注册表：name -> Probe。语义对齐 tool.NewRegistry：
// nil、Spec.Validate 失败、重名 → 拒绝注册。
type Registry struct {
	byName map[string]Probe
	order  []string // 注册顺序，保证确定性
}

// NewRegistry 构造探针注册表。
func NewRegistry(ps ...Probe) (*Registry, error) {
	r := &Registry{byName: make(map[string]Probe, len(ps))}
	for _, p := range ps {
		if p == nil {
			return nil, fmt.Errorf("hostprobe registry: nil probe")
		}
		spec := p.Spec()
		if err := spec.Validate(); err != nil {
			return nil, fmt.Errorf("hostprobe registry: %w", err)
		}
		if _, dup := r.byName[spec.Name]; dup {
			return nil, fmt.Errorf("hostprobe registry: 探针重名 %q", spec.Name)
		}
		r.byName[spec.Name] = p
		r.order = append(r.order, spec.Name)
	}
	return r, nil
}

// Get 按名取探针。
func (r *Registry) Get(name string) (Probe, bool) {
	p, ok := r.byName[name]
	return p, ok
}

// Specs 按注册序返回全部探针目录。
func (r *Registry) Specs() []tool.Spec {
	out := make([]tool.Spec, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name].Spec())
	}
	return out
}

// Readers 按注册序把每个探针适配为 tool.Reader（供只读 Registry 组合）。
func (r *Registry) Readers() []tool.Reader {
	out := make([]tool.Reader, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, NewReader(r.byName[name]))
	}
	return out
}

// Reader 把 Probe 适配为 tool.Reader：预检结果缓存（不变量 2），
// 预检失败 → 显式错误、Collect 永不执行（不变量 1）。
// 同时实现 tool.Preflighter——rca Session 经该接口在只读循环内预检，
// 失败转 gate_deny 审计事件；本结构自身缓存保证 Check 全局恰好一次。
type Reader struct {
	p        Probe
	checkErr error
	checked  bool
}

// NewReader 构造适配 Reader。
func NewReader(p Probe) *Reader { return &Reader{p: p} }

// Spec 透传探针自描述。
func (r *Reader) Spec() tool.Spec { return r.p.Spec() }

// Check 运行能力预检（tool.Preflighter）；结果缓存。
func (r *Reader) Check(ctx context.Context) error {
	if !r.checked {
		r.checkErr = r.p.Check(ctx)
		r.checked = true
	}
	return r.checkErr
}

// Read 执行采集。预检失败 → 显式错误（诚实失败，不装数据）。
func (r *Reader) Read(ctx context.Context, q tool.Query) (json.RawMessage, error) {
	if err := r.Check(ctx); err != nil {
		return nil, fmt.Errorf("hostprobe %s: 预检失败: %w", r.p.Spec().Name, err)
	}
	if !q.ValidKind() {
		return nil, fmt.Errorf("hostprobe %s: 非法 query kind %q", r.p.Spec().Name, q.Kind)
	}
	return r.p.Collect(ctx, q)
}
