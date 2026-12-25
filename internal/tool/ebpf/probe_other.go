//go:build !linux

// 非 Linux 编译位：环境探测显式失败（诚实失败，不装数据）。
// 开发机（macOS）与 Windows 上 LinuxProbe.Check 必须显式报平台不支持；
// 离线评测走 FixtureProbe（跨平台纯数据通道）。

package ebpf

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// probeEnvironment 非 linux 无环境可探：返回平台错误。
func probeEnvironment() (probeEnv, error) {
	return probeEnv{GOOS: runtime.GOOS}, fmt.Errorf("ebpf: 主机探针仅支持 linux，当前 %s（fixture 路径见 FixtureProbe）", runtime.GOOS)
}

// LinuxProbe 真实采集探针位（非 linux 平台的编译占位：Check 恒失败）。
// 与 linux 位同名同职责——平台差异只在 Check 结果，不在工具身份。
type LinuxProbe struct{}

// ErrRealCollection 真实采集未交付/平台不支持的显式错误。
var ErrRealCollection = fmt.Errorf("ebpf: 真实 BPF 采集未交付（T2 受控验证单）；本位显式未实现，不装数据")

// Spec 与 linux 位一致的工具自描述（Requirements 声明真实采集所需环境）。
func (p *LinuxProbe) Spec() tool.Spec {
	return tool.Spec{
		Name: "host.probe",
		Desc: "只读主机观测（eBPF 真实采集；T2 受控验证）：cpu/memory/io/process/thread",
		Perm: tool.PermReadOnly,
		Fallback: tool.Fallback{
			OnError:    "abort",
			MaxRetries: 0,
		},
		Requirements: tool.Requirements{
			Platform:      tool.PlatformLinux,
			MinKernel:     "5.8",
			Capabilities:  []string{tool.CapBPF, tool.CapPerfMon},
			MaxRingBytes:  16 << 20,
			MaxSampleHz:   99,
			LoadTimeoutMS: 5000,
		},
	}
}

// Check 非 linux 恒失败（平台不支持，诚实失败）。
func (p *LinuxProbe) Check(_ context.Context) error {
	env, err := probeEnvironment()
	if err != nil {
		return err
	}
	return checkEnv(p.Spec().Requirements, env)
}

// Collect 恒返显式错误（预检已拦，双保险）。
func (p *LinuxProbe) Collect(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	return nil, ErrRealCollection
}
