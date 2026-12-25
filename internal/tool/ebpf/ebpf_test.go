package ebpf

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func writeFixture(t *testing.T, root, domain, body string) {
	t.Helper()
	path := fixturePath(root, domain)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDomainEnums(t *testing.T) {
	for _, d := range []string{DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread, DomainNetwork, DomainOS} {
		if !ValidDomain(d) {
			t.Fatalf("域 %q 应合法", d)
		}
	}
	for _, d := range []string{DomainNetwork, DomainOS} {
		if FirstBatch(d) {
			t.Fatalf("域 %q 不属于首批", d)
		}
	}
	for _, d := range []string{DomainCPU, DomainMemory, DomainIO, DomainProcess, DomainThread} {
		if !FirstBatch(d) {
			t.Fatalf("域 %q 属于首批", d)
		}
	}
	if ValidDomain("gpu") {
		t.Fatal("未知域必须拒绝")
	}
}

func TestNewFixtureProbeValidatesDomains(t *testing.T) {
	if _, err := NewFixtureProbe("root", []string{"gpu"}); err == nil {
		t.Fatal("非法域必须拒绝")
	}
	if _, err := NewFixtureProbe("root", []string{DomainNetwork}); err == nil {
		t.Fatal("二批域必须在构造期拒绝（未交付即不可启用）")
	}
	if _, err := NewFixtureProbe("root", nil); err != nil {
		t.Fatalf("空启用集=首批全部，应合法: %v", err)
	}
}

func TestFixtureProbeCollect(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, DomainCPU, `{"domain":"cpu","oncpu_total":1000}`)
	writeFixture(t, root, DomainMemory, `{"domain":"memory","used_percent":71.5}`)

	p, err := NewFixtureProbe(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: DomainCPU})
	if err != nil {
		t.Fatal(err)
	}
	// canonical 输出：键排序
	if string(data) != `{"domain":"cpu","oncpu_total":1000}` {
		t.Fatalf("canonical 输出不符: %s", data)
	}
	if !json.Valid(data) {
		t.Fatalf("输出必须是合法 JSON: %s", data)
	}

	// Spec：host.probe / read_only / abort / 零 Requirements（fixture 路径跨平台）
	spec := p.Spec()
	if spec.Name != "host.probe" || spec.Perm != tool.PermReadOnly || spec.Fallback.OnError != "abort" {
		t.Fatalf("Spec 不符: %+v", spec)
	}
	if !spec.Requirements.IsZero() {
		t.Fatalf("FixtureProbe 不应声明 Requirements: %+v", spec.Requirements)
	}
}

func TestFixtureProbeHonestFailures(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, DomainCPU, `{"domain":"cpu"}`)
	p, _ := NewFixtureProbe(root, nil)

	// kind 校验
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "metric", Target: DomainCPU}); err == nil {
		t.Fatal("kind!=host 必须拒绝")
	}
	// 非法域
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: "gpu"}); err == nil {
		t.Fatal("非法域必须拒绝")
	}
	// 二批域：声明在案、显式未交付
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: DomainNetwork}); err == nil {
		t.Fatal("二批域必须显式拒绝（诚实失败）")
	}
	// 缺 fixture 文件
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: DomainMemory}); err == nil {
		t.Fatal("缺 fixture 必须显式报错")
	}
	// Check 同样暴露缺文件
	if err := p.Check(context.Background()); err == nil {
		t.Fatal("Check 必须暴露缺 fixture")
	}
}

func TestFixtureProbeEnabledSubset(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, DomainCPU, `{"domain":"cpu"}`)
	p, err := NewFixtureProbe(root, []string{DomainCPU})
	if err != nil {
		t.Fatal(err)
	}
	// 启用集内：通过（Check 也只校验启用域——memory 未启用不参与预检）
	if err := p.Check(context.Background()); err != nil {
		t.Fatalf("启用域 Check 应通过: %v", err)
	}
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: DomainMemory}); err == nil {
		t.Fatal("未启用域必须拒绝")
	}
	// 坏 JSON
	writeFixture(t, root, DomainCPU, `{broken`)
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: DomainCPU}); err == nil {
		t.Fatal("非法 JSON 必须显式报错")
	}
}
