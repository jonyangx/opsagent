//go:build !linux

// 非 linux 平台的编译位自检：LinuxProbe.Check 必须显式报平台不支持
// （诚实失败；fixture 路径不受影响）。
package ebpf

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func TestLinuxProbeCheckPlatformDenied(t *testing.T) {
	p := &LinuxProbe{}
	err := p.Check(context.Background())
	if err == nil {
		t.Fatal("非 linux 平台 Check 必须显式失败")
	}
	if !strings.Contains(err.Error(), "linux") {
		t.Fatalf("错误信息必须说明平台要求: %v", err)
	}
	// 预检失败之下 Collect 是双保险的显式未实现
	if _, err := p.Collect(context.Background(), QueryForTest()); !errors.Is(err, ErrRealCollection) {
		t.Fatalf("Collect 必须恒返 ErrRealCollection: %v", err)
	}
	// Requirements 完整声明（spec §7：运行要求以类型落档）
	if p.Spec().Requirements.Platform != "linux" || len(p.Spec().Requirements.Capabilities) == 0 {
		t.Fatalf("真实采集位必须声明完整 Requirements: %+v", p.Spec().Requirements)
	}
}

func QueryForTest() tool.Query {
	return tool.Query{Kind: "host", Target: DomainCPU}
}
