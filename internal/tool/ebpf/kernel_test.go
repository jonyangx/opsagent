package ebpf

import (
	"errors"
	"fmt"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func TestParseKernel(t *testing.T) {
	cases := []struct {
		in   string
		want kernelVer
		ok   bool
	}{
		{"5.8", kernelVer{5, 8}, true},
		{"6.1.0", kernelVer{6, 1, 0}, true},
		{"6.1.0-1014-gcp", kernelVer{6, 1, 0}, true},
		{"5", kernelVer{5}, true},
		{"", nil, false},
		{"v6.1", nil, false},
	}
	for _, tc := range cases {
		got, err := parseKernel(tc.in)
		if (err == nil) != tc.ok {
			t.Fatalf("parseKernel(%q)=%v err=%v", tc.in, got, err)
		}
		if tc.ok && compareKernel(got, tc.want) != 0 {
			t.Fatalf("parseKernel(%q)=%v 期望 %v", tc.in, got, tc.want)
		}
	}
}

func TestCompareKernel(t *testing.T) {
	cases := []struct {
		a, b kernelVer
		want int
	}{
		{kernelVer{5, 8}, kernelVer{5, 8}, 0},
		{kernelVer{6, 1}, kernelVer{5, 8}, 1},
		{kernelVer{5, 7}, kernelVer{5, 8}, -1},
		{kernelVer{5, 8}, kernelVer{5, 8, 1}, -1}, // 缺失段按 0
		{kernelVer{6}, kernelVer{5, 9, 3}, 1},
	}
	for _, tc := range cases {
		if got := compareKernel(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareKernel(%v,%v)=%d 期望 %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseCapEff(t *testing.T) {
	// CAP_BPF(39) | CAP_PERFMON(38) | CAP_SYS_ADMIN(21)
	full := (uint64(1) << 39) | (uint64(1) << 38) | (uint64(1) << 21)
	got, err := parseCapEff(fmt.Sprintf("%x", full))
	if err != nil || got != full {
		t.Fatalf("parseCapEff=%x err=%v 期望 %x", got, err, full)
	}
	if _, err := parseCapEff("nothex"); err == nil {
		t.Fatal("非法 CapEff 必须报错")
	}
}

func TestCheckEnv(t *testing.T) {
	allCaps := (uint64(1) << 39) | (uint64(1) << 38) | (uint64(1) << 21)
	linuxOK := probeEnv{GOOS: "linux", Kernel: kernelVer{6, 1}, CapEff: allCaps, BTF: true}
	req := tool.Requirements{Platform: tool.PlatformLinux, MinKernel: "5.8", Capabilities: []string{tool.CapBPF, tool.CapPerfMon}}

	if err := checkEnv(req, linuxOK); err != nil {
		t.Fatalf("达标环境必须通过: %v", err)
	}
	if err := checkEnv(req, probeEnv{GOOS: "darwin", Kernel: kernelVer{24}, CapEff: allCaps, BTF: true}); err == nil {
		t.Fatal("平台不匹配必须拒绝")
	}
	if err := checkEnv(req, probeEnv{GOOS: "linux", Kernel: kernelVer{5, 4}, CapEff: allCaps, BTF: true}); err == nil {
		t.Fatal("内核低于基线必须拒绝（D23 显式拒绝）")
	}
	noBPF := probeEnv{GOOS: "linux", Kernel: kernelVer{6, 1}, CapEff: (uint64(1) << 38) | (uint64(1) << 21), BTF: true}
	if err := checkEnv(req, noBPF); err == nil || !errors.Is(err, err) && !contains(err.Error(), "CAP_BPF") {
		t.Fatalf("缺 CAP_BPF 必须拒绝: %v", err)
	}
	noBTF := probeEnv{GOOS: "linux", Kernel: kernelVer{6, 1}, CapEff: allCaps, BTF: false}
	if err := checkEnv(req, noBTF); err == nil {
		t.Fatal("无 BTF 必须拒绝（D23 不做受限降级）")
	}
	// 零值 Requirements 对任何环境通过（纯软件路径）
	if err := checkEnv(tool.Requirements{}, probeEnv{GOOS: "darwin"}); err != nil {
		t.Fatalf("零值要求不应拒绝: %v", err)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
