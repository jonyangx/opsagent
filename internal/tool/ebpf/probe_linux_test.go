//go:build linux

// linux 真机 smoke：环境探测成功、版本解析合理、Collect 恒返显式未实现。
// 不断言 capability/BTF（CI runner 环境差异大），只断言预检实现路径可达。
package ebpf

import (
	"context"
	"errors"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func TestProbeEnvLinuxSmoke(t *testing.T) {
	env, err := probeEnvironment()
	if err != nil {
		t.Fatalf("linux 环境探测不应失败: %v", err)
	}
	if env.GOOS != "linux" || len(env.Kernel) == 0 {
		t.Fatalf("环境探测结果不完整: %+v", env)
	}
	if _, err := (&LinuxProbe{}).Collect(context.Background(), tool.Query{Kind: "host", Target: DomainCPU}); !errors.Is(err, ErrRealCollection) {
		t.Fatalf("T1 期 Collect 必须恒返 ErrRealCollection: %v", err)
	}
}
