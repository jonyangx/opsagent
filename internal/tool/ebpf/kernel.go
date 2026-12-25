// 内核版本/capability/BTF 预检的纯逻辑（无 build tag，跨平台可测）。
// 实际环境探测见 probe_linux.go（linux）与 probe_other.go（!linux）。

package ebpf

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// Linux capability 位号（include/uapi/linux/capability.h）。
const (
	capBitSysAdmin = 21
	capBitPerfmon  = 38
	capBitBPF      = 39
)

var capBits = map[string]uint64{
	tool.CapBPF:      1 << capBitBPF,
	tool.CapPerfMon:  1 << capBitPerfmon,
	tool.CapSysAdmin: 1 << capBitSysAdmin,
}

// kernelVer 内核版本（segment 缺省按 0 处理："5.8" < "5.8.1"）。
type kernelVer []int

// parseKernel 解析 "6.1.0" / "5.8"；容忍发行版后缀（"6.1.0-1014-gcp" → [6,1,0]）。
func parseKernel(s string) (kernelVer, error) {
	// 截断到首个既非数字也非 '.' 的字符
	end := len(s)
	for i, c := range s {
		if c != '.' && (c < '0' || c > '9') {
			end = i
			break
		}
	}
	s = s[:end]
	if s == "" {
		return nil, fmt.Errorf("ebpf: 空内核版本")
	}
	var v kernelVer
	for _, seg := range strings.Split(s, ".") {
		n, err := strconv.Atoi(seg)
		if err != nil {
			return nil, fmt.Errorf("ebpf: 非法内核版本段 %q: %w", seg, err)
		}
		v = append(v, n)
	}
	return v, nil
}

// compareKernel 逐段比较；缺失段按 0。返回 -1/0/1。
func compareKernel(a, b kernelVer) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		switch {
		case av < bv:
			return -1
		case av > bv:
			return 1
		}
	}
	return 0
}

// parseCapEff 解析 /proc/self/status 的 CapEff 十六进制位串。
func parseCapEff(hex string) (uint64, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(hex), 16, 64)
	if err != nil {
		return 0, fmt.Errorf("ebpf: 非法 CapEff %q: %w", hex, err)
	}
	return v, nil
}

// probeEnv 环境探测结果（由 build-tag 文件填充）。
type probeEnv struct {
	GOOS   string
	Kernel kernelVer
	CapEff uint64
	BTF    bool // /sys/kernel/btf/vfs 存在
}

// checkEnv 纯函数预检：Requirements vs 环境。BTF 仅在声明 linux 平台时要求
// （D23 口径：无 BTF 显式拒绝，不做受限降级）。
func checkEnv(req tool.Requirements, env probeEnv) error {
	if req.Platform != "" && env.GOOS != req.Platform {
		return fmt.Errorf("ebpf: 需要平台 %s，当前 %s（诚实失败，不装数据）", req.Platform, env.GOOS)
	}
	if req.Platform == tool.PlatformLinux && !env.BTF {
		return fmt.Errorf("ebpf: 无 BTF（/sys/kernel/btf/vfs 缺失），按 D23 显式拒绝，不做受限降级")
	}
	if req.MinKernel != "" {
		minVer, err := parseKernel(req.MinKernel)
		if err != nil {
			return err
		}
		if compareKernel(env.Kernel, minVer) < 0 {
			return fmt.Errorf("ebpf: 内核 %v 低于基线 %s（诚实失败，不装数据）", env.Kernel, req.MinKernel)
		}
	}
	for _, c := range req.Capabilities {
		bit, ok := capBits[c]
		if !ok {
			return fmt.Errorf("ebpf: 未知 capability %q", c)
		}
		if env.CapEff&bit == 0 {
			return fmt.Errorf("ebpf: 缺少 capability %s（诚实失败，不提权）", c)
		}
	}
	return nil
}
