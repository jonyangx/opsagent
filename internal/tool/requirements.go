// Requirements 工具运行能力要求（spec 2026-12-25 工具插件架构 §3/§7，D20 方案 A）。
//
// 设计裁决：权限级别（Perm）回答「这次观察是否可信、可入证据账本」；
// Requirements 回答「这个进程有没有资格在当前环境跑」。两个正交问题不混入
// 同一个枚举——eBPF 探针语义只读（PermReadOnly），但加载 BPF 程序需要 Linux
// 特权与内核基线。特权与平台约束全部进本结构：注册期 Validate、运行前由
// Preflighter.Check 预检，预检失败转 gate_deny 审计事件（拒绝可复核）。
//
// 资源上限（MaxRingBytes/MaxSampleHz/LoadTimeoutMS）是安全护栏：采样类工具
// 必须在注册期声明上限，超限环境拒绝运行，不接受运行期无上限采样。

package tool

import (
	"fmt"
	"regexp"
)

// PlatformLinux 主机探针当前唯一支持的平台（eBPF 语义绑 Linux）。
// 新增平台是显式扩枚举的评审项（红线 #9：接口只在首个真实实现时扩），不预设。
const PlatformLinux = "linux"

// capability 白名单：Linux capabilities 中与只读观测相关的子集。
// 高危 capability（如 CAP_SYS_ADMIN 之外的写路径能力）不进白名单。
const (
	CapBPF      = "CAP_BPF"
	CapPerfMon  = "CAP_PERFMON"
	CapSysAdmin = "CAP_SYS_ADMIN" // 旧内核（<5.8）BPF 的兼容路径，Check 期按内核版本裁决
)

var kernelPattern = regexp.MustCompile(`^\d+(\.\d+){1,2}$`)

// Requirements 声明工具运行所需的平台、内核基线、Linux capabilities 与资源上限。
// 零值 = 无要求（纯软件工具如火焰图分析不声明任何要求）。
type Requirements struct {
	Platform      string   `yaml:"platform,omitempty" json:"platform,omitempty"`         // ""=任意；仅支持 linux
	MinKernel     string   `yaml:"min_kernel,omitempty" json:"min_kernel,omitempty"`     // 如 "5.8"
	Capabilities  []string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"` // 所需 Linux capabilities
	MaxRingBytes  int64    `yaml:"max_ring_bytes,omitempty" json:"max_ring_bytes,omitempty"`
	MaxSampleHz   int      `yaml:"max_sample_hz,omitempty" json:"max_sample_hz,omitempty"`
	LoadTimeoutMS int      `yaml:"load_timeout_ms,omitempty" json:"load_timeout_ms,omitempty"`
}

// IsZero 报告是否未声明任何要求。
func (r Requirements) IsZero() bool {
	return r.Platform == "" && r.MinKernel == "" && len(r.Capabilities) == 0 &&
		r.MaxRingBytes == 0 && r.MaxSampleHz == 0 && r.LoadTimeoutMS == 0
}

// Validate 构造期校验：非法平台、内核版本格式、capability 白名单与跨字段一致性。
func (r Requirements) Validate() error {
	switch r.Platform {
	case "", PlatformLinux:
	default:
		return fmt.Errorf("requirements: 非法平台 %q（仅支持 %q，新增平台须显式扩枚举）", r.Platform, PlatformLinux)
	}
	if r.MinKernel != "" && !kernelPattern.MatchString(r.MinKernel) {
		return fmt.Errorf("requirements: 非法内核版本 %q（期望 major.minor[.patch]）", r.MinKernel)
	}
	for _, c := range r.Capabilities {
		switch c {
		case CapBPF, CapPerfMon, CapSysAdmin:
		default:
			return fmt.Errorf("requirements: capability %q 不在白名单（%s|%s|%s）", c, CapBPF, CapPerfMon, CapSysAdmin)
		}
	}
	if len(r.Capabilities) > 0 && r.Platform != PlatformLinux {
		return fmt.Errorf("requirements: 声明 capabilities 必须显式声明 platform=%s", PlatformLinux)
	}
	if r.MaxRingBytes < 0 || r.MaxSampleHz < 0 || r.LoadTimeoutMS < 0 {
		return fmt.Errorf("requirements: 资源上限不得为负")
	}
	return nil
}
