// Package ebpf 是主机观测工具 host.probe：eBPF 探针六域（spec 2026-12-25 §5）。
//
// 域 → Query.Target 映射（数据切片维度；spec 表格的「process/thread」叙事域
// 拆为 process 与 thread 两个 target）：
//
//	cpu | memory | io | process | thread   首批（T1 离线管道）
//	network | os                            二批（T3，显式不支持，诚实失败）
//
// 协程边界（spec §1 澄清）：goroutine 是 Go runtime 用户态调度，内核不感知，
// 纯 eBPF 无协程维度——协程观测由 profile 剖析数据供给
// （internal/tool/flamegraph）。
//
// 交付分层（spec §9）：
//   - T1（本包现状）：FixtureProbe 离线管道——读脱敏 fixtures、canonical 输出，
//     公开 CI 与开发机（含 macOS）全绿，不依赖真实内核与特权。
//   - T2：LinuxProbe 真实采集位——Check 做平台/内核/ capability/BTF 预检
//     （纯 Go，无 cgo；预检逻辑跨平台可测），Collect 显式未实现，绝不装数据。
//     cilium/ebpf 依赖在 T2 受控验证单落地（spec §9 T2；check_deps 门禁审）。
//
// 平台约束：真实采集仅 linux（Requirements 声明 + Check 预检 + build tag 隔离）；
// 非 linux 编译位返回显式平台错误。资源护栏（ring buffer/采样频率/加载超时）
// 在 LinuxProbe.Spec 注册期声明。
package ebpf

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// 探针域枚举（Query.Target 值）。二批域保留枚举但显式拒绝采集——
// 「声明在案、诚实未交付」，与 telemetry 对 trace 的处理同语义。
const (
	DomainCPU     = "cpu"
	DomainMemory  = "memory"
	DomainIO      = "io"
	DomainProcess = "process"
	DomainThread  = "thread"
	DomainNetwork = "network" // 二批 T3
	DomainOS      = "os"      // 二批 T3
)

// ValidDomain 报告 target 是否为合法探针域。
func ValidDomain(t string) bool {
	switch t {
	case DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread, DomainNetwork, DomainOS:
		return true
	}
	return false
}

// FirstBatch 报告域是否属于首批交付（T1）。
func FirstBatch(t string) bool {
	switch t {
	case DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread:
		return true
	}
	return false
}

// fixturePath 域 → fixture 文件（<root>/host/<domain>.json）。
func fixturePath(root, domain string) string {
	return filepath.Join(root, "host", domain+".json")
}

// FixtureProbe 离线探针：读脱敏 fixtures（<root>/host/<domain>.json），canonical 输出。
// Requirements 零值——fixture 路径是纯数据通道，跨平台可用；真实采集的运行要求
// 由 LinuxProbe.Spec 声明（两条路径同一 Reader 接口，spec §5「诚实声明」）。
type FixtureProbe struct {
	Root    string   // fixture 目录（如 eval/fixtures/host-cpu-saturation）
	Domains []string // 启用域子集（非空时必须是首批域）；空 = 首批全部
}

// NewFixtureProbe 构造离线探针；非法或二批域 → 显式错误（fail-fast）。
func NewFixtureProbe(root string, domains []string) (*FixtureProbe, error) {
	for _, d := range domains {
		if !FirstBatch(d) {
			return nil, fmt.Errorf("ebpf: 非法或未交付的探针域 %q（首批 %v）", d, firstBatchList())
		}
	}
	return &FixtureProbe{Root: root, Domains: domains}, nil
}

func firstBatchList() []string {
	return []string{DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread}
}

// enabledDomains 解析启用集（确定性序：枚举声明序）。
func (p *FixtureProbe) enabledDomains() []string {
	if len(p.Domains) == 0 {
		return firstBatchList()
	}
	return p.Domains
}

// Spec 工具自描述（工具清单唯一事实源）。
func (p *FixtureProbe) Spec() tool.Spec {
	return tool.Spec{
		Name:     "host.probe",
		Desc:     "只读主机观测（eBPF 探针；离线经 fixture 源）：cpu/memory/io/process/thread",
		Perm:     tool.PermReadOnly,
		Fallback: tool.Fallback{OnError: "abort", MaxRetries: 0},
	}
}

// Check 预检：逐启用域读 fixture 并校验 JSON 合法（离线路径的「能力」= 数据可用）。
func (p *FixtureProbe) Check(_ context.Context) error {
	for _, d := range p.enabledDomains() {
		if _, err := p.load(d); err != nil {
			return err
		}
	}
	return nil
}

// Collect 执行域采集：kind/target/启用集逐层校验，输出 canonical JSON。
func (p *FixtureProbe) Collect(_ context.Context, q tool.Query) (json.RawMessage, error) {
	if q.Kind != "host" {
		return nil, fmt.Errorf("ebpf: host.probe 只接受 kind=host，实得 %q", q.Kind)
	}
	if !ValidDomain(q.Target) {
		return nil, fmt.Errorf("ebpf: 非法探针域 %q（合法 %v）", q.Target, []string{
			DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread, DomainNetwork, DomainOS})
	}
	if !FirstBatch(q.Target) {
		return nil, fmt.Errorf("ebpf: 探针域 %q 属二批（T3 未交付，诚实失败）", q.Target)
	}
	if len(p.Domains) > 0 && !containsStr(p.Domains, q.Target) {
		return nil, fmt.Errorf("ebpf: 探针域 %q 未启用（本次启用集 %v）", q.Target, p.Domains)
	}
	return p.load(q.Target)
}

// load 读 fixture 并 canonical 化（map 键排序、无空白，与 telemetry.FileSource 同语义）。
func (p *FixtureProbe) load(domain string) (json.RawMessage, error) {
	path := fixturePath(p.Root, domain)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ebpf: 读 fixture %s: %w", path, err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("ebpf: fixture %s 非法 JSON: %w", path, err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
