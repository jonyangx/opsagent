package eval

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadCases(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{dir, filepath.Join(dir, "missing")} {
		if _, err := LoadCases(d); err == nil {
			t.Fatal("accepted empty or missing directory")
		}
	}
	const base = "synthetic: true\nname: c\nfixture: f\nplanner: {runbook: r}\n"
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"[", "name: x", "synthetic: true", base, base + "assert: [{unknown: {}}]", base + "assert: [{diagnosis: {}, max_steps: {}}]", base + "expect: {assertion_fails: other}", base + "expect: {assertion_fails: evidence_resolves}"} {
		write("b.yml", bad)
		if _, err := LoadCases(dir); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	write("b.yml", base+"expect: {assertion_fails: evidence_resolves, obs_id: obs_9999}")
	write("a.yaml", base+"budget: {max_wall_ms: 5}\nassert: [{max_steps: {at_most: 2}}]")
	write("ignore.txt", "bad")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases, err := LoadCases(dir)
	if err != nil || len(cases) != 2 || cases[0].Assert[0].Args["at_most"] != 2 || cases[0].Budget.MaxWall != 5*time.Millisecond || cases[1].Expect.ObsID != "obs_9999" {
		t.Fatalf("%+v %v", cases, err)
	}
	// tools 缺省 = [telemetry]（DSL 归一化）
	if len(cases[0].Tools) != 1 || cases[0].Tools[0] != "telemetry" {
		t.Fatalf("缺省 tools 应为 [telemetry]，实得 %v", cases[0].Tools)
	}
}

func TestLoadCasesTools(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const base = "synthetic: true\nname: c\nfixture: f\nplanner: {runbook: r}\nassert: [{diagnosis: {}}]\n"

	// 未知 token fail-fast（DSL 词表锁死）
	write("b.yaml", base+"tools: [telemetry, ghost]\n")
	if _, err := LoadCases(dir); err == nil {
		t.Fatal("未知工具 token 必须拒绝")
	}
	// 重复 token 拒绝（注册序 = 列表序，重复即漂移隐患）
	write("b.yaml", base+"tools: [telemetry, telemetry]\n")
	if _, err := LoadCases(dir); err == nil {
		t.Fatal("重复工具 token 必须拒绝")
	}
	// 合法集：归一化保序
	write("b.yaml", base+"tools: [host, telemetry, flamegraph]\n")
	cases, err := LoadCases(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"host", "telemetry", "flamegraph"}
	if len(cases[0].Tools) != 3 || cases[0].Tools[0] != want[0] || cases[0].Tools[2] != want[2] {
		t.Fatalf("tools 保序不符: %v", cases[0].Tools)
	}
}
