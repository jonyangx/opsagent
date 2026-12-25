//go:build linux

// Linux 环境探测：uname / proc/self/status CapEff / BTF 存在性。
// 纯 Go + stdlib，零 cgo（spec §5 硬要求：不破坏六平台交叉编译）。

package ebpf

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// btfPath BTF 类型信息入口（CO-RE 前提）。
const btfPath = "/sys/kernel/btf/vfs"

// probeEnv 探测当前运行环境。
func probeEnvironment() (probeEnv, error) {
	env := probeEnv{GOOS: runtime.GOOS}
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return env, fmt.Errorf("ebpf: uname: %w", err)
	}
	k, err := parseKernel(utsString(u.Release))
	if err != nil {
		return env, err
	}
	env.Kernel = k
	status, err := os.ReadFile("/proc/self/status")
	if err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if hex, ok := strings.CutPrefix(line, "CapEff:"); ok {
				env.CapEff, err = parseCapEff(hex)
				if err != nil {
					return env, err
				}
				break
			}
		}
	}
	env.BTF = fileExists(btfPath)
	return env, nil
}

// utsString 把 Utsname 的 int8 数组转字符串（到 NUL 为止）。
func utsString(a [65]int8) string {
	b := make([]byte, 0, len(a))
	for _, c := range a {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// LinuxProbe 真实采集探针位（T2 受控验证单交付实际 BPF 加载；spec §9）。
// T1 现状：Check 做完整环境预检（平台/内核/capability/BTF），Collect 显式未实现。
// Spec 声明完整 Requirements（运行要求以类型落档，非散文承诺）。
type LinuxProbe struct{}

// ErrRealCollection 真实采集未交付的显式错误（T2 落地前恒返）。
var ErrRealCollection = fmt.Errorf("ebpf: 真实 BPF 采集未交付（T2 受控验证单）；本位显式未实现，不装数据")

// Spec 真实采集的工具自描述：特权与资源护栏全部进 Requirements（spec §7）。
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
			MinKernel:     "5.8", // D23 基线（BTF 可用优先）
			Capabilities:  []string{tool.CapBPF, tool.CapPerfMon},
			MaxRingBytes:  16 << 20,
			MaxSampleHz:   99,
			LoadTimeoutMS: 5000,
		},
	}
}

// Check 预检：Requirements vs 实际环境。失败显式报错（Gate 拒绝语义由引擎落地）。
func (p *LinuxProbe) Check(_ context.Context) error {
	env, err := probeEnvironment()
	if err != nil {
		return err
	}
	return checkEnv(p.Spec().Requirements, env)
}

// Collect 真实采集——T2 落地前恒返显式错误（诚实失败，不装数据；
// 与 exec.Approval 桩同语义）。
func (p *LinuxProbe) Collect(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	return nil, ErrRealCollection
}
