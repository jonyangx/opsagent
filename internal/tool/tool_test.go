package tool

import (
	"context"
	"encoding/json"
	"testing"
)

func okSpec(name string) Spec {
	return Spec{Name: name, Desc: "test", Perm: PermReadOnly, Fallback: Fallback{OnError: "abort"}}
}

type fakeReader struct{ spec Spec }

func (f fakeReader) Spec() Spec { return f.spec }
func (f fakeReader) Read(_ context.Context, _ Query) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

// 架构不变量④：重复工具名 / 非法 Spec 被注册表拒绝。
func TestRegistryRejects(t *testing.T) {
	if _, err := NewRegistry(fakeReader{okSpec("a")}, fakeReader{okSpec("a")}); err == nil {
		t.Fatal("重名工具必须被拒绝")
	}
	bad := okSpec("b")
	bad.Perm = "root" // 非法权限级别
	if _, err := NewRegistry(fakeReader{bad}); err == nil {
		t.Fatal("非法权限级别必须被拒绝")
	}
	bad2 := okSpec("c")
	bad2.Fallback.OnError = "ignore" // 非法回退策略
	if _, err := NewRegistry(fakeReader{bad2}); err == nil {
		t.Fatal("非法回退策略必须被拒绝")
	}
	if _, err := NewRegistry(fakeReader{Spec{Name: "", Perm: PermReadOnly, Fallback: Fallback{OnError: "abort"}}}); err == nil {
		t.Fatal("缺 name 必须被拒绝")
	}
	bad3 := okSpec("d")
	bad3.Requirements = Requirements{Platform: "plan9"} // 非法平台
	if _, err := NewRegistry(fakeReader{bad3}); err == nil {
		t.Fatal("非法 Requirements 必须被拒绝注册")
	}
}

// 注册表基础行为：Get/Specs。
func TestRegistryGetAndSpecs(t *testing.T) {
	reg, err := NewRegistry(fakeReader{okSpec("x")}, fakeReader{okSpec("y")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("x"); !ok {
		t.Fatal("x 应已注册")
	}
	if _, ok := reg.Get("z"); ok {
		t.Fatal("z 不应注册")
	}
	specs := reg.Specs()
	if len(specs) != 2 || specs[0].Name != "x" || specs[1].Name != "y" {
		t.Fatalf("Specs 顺序必须确定（注册序）: %+v", specs)
	}
}

// 架构不变量⑤：Gate 自治×权限矩阵（PermDangerous 任何档位拒绝）。
func TestGateMatrix(t *testing.T) {
	cases := []struct {
		aut   Autonomy
		level PermLevel
		want  bool // true=放行
	}{
		{AutonomyInvestigate, PermReadOnly, true},
		{AutonomyInvestigate, PermWriteApprove, false},
		{AutonomyInvestigate, PermWriteAuto, false},
		{AutonomyInvestigate, PermDangerous, false},
		{AutonomyCopilot, PermReadOnly, true},
		{AutonomyCopilot, PermWriteApprove, true},
		{AutonomyCopilot, PermWriteAuto, false},
		{AutonomyCopilot, PermDangerous, false},
		{AutonomyAutopilot, PermReadOnly, true},
		{AutonomyAutopilot, PermWriteApprove, true},
		{AutonomyAutopilot, PermWriteAuto, true},
		{AutonomyAutopilot, PermDangerous, false}, // 高危任何档位拒绝
		{"rogue", PermReadOnly, false},            // 未知档位全拒
	}
	for _, tc := range cases {
		err := NewGate(tc.aut).Allow(tc.level)
		got := err == nil
		if got != tc.want {
			t.Fatalf("gate(%s,%s)=%v 期望 %v (err=%v)", tc.aut, tc.level, got, tc.want, err)
		}
	}
}

// Query 枚举校验（红线 #9：Parse/Validate 期拒绝非法 kind）。
func TestQueryKindValidation(t *testing.T) {
	for _, k := range []string{"metric", "log", "trace", "event", "topology", "change", "host", "profile"} {
		if !(Query{Kind: k}).ValidKind() {
			t.Fatalf("kind %q 应合法", k)
		}
	}
	for _, k := range []string{"network", "HOST", ""} {
		if (Query{Kind: k}).ValidKind() {
			t.Fatalf("未知 kind %q 必须拒绝", k)
		}
	}
}

// Requirements 校验矩阵（spec 2026-12-25 §7：平台/内核/caps 白名单/跨字段/资源上限）。
func TestRequirementsValidate(t *testing.T) {
	cases := []struct {
		name string
		req  Requirements
		ok   bool
	}{
		{"零值=无要求", Requirements{}, true},
		{"linux 平台", Requirements{Platform: PlatformLinux}, true},
		{"非白名单平台", Requirements{Platform: "darwin"}, false},
		{"合法内核版本", Requirements{MinKernel: "5.8"}, true},
		{"三段内核版本", Requirements{MinKernel: "5.8.18"}, true},
		{"非法内核版本", Requirements{MinKernel: "v5"}, false},
		{"caps 需显式 linux", Requirements{Capabilities: []string{CapBPF}}, false},
		{"caps+linux 合法", Requirements{Platform: PlatformLinux, Capabilities: []string{CapBPF, CapPerfMon}}, true},
		{"caps 白名单外", Requirements{Platform: PlatformLinux, Capabilities: []string{"CAP_NET_ADMIN"}}, false},
		{"负资源上限", Requirements{MaxSampleHz: -1}, false},
		{"负 buffer 上限", Requirements{MaxRingBytes: -1}, false},
		{"合法资源上限", Requirements{Platform: PlatformLinux, MinKernel: "5.8", Capabilities: []string{CapBPF}, MaxRingBytes: 1 << 20, MaxSampleHz: 99, LoadTimeoutMS: 5000}, true},
	}
	for _, tc := range cases {
		err := tc.req.Validate()
		if (err == nil) != tc.ok {
			t.Fatalf("%s: Validate=%v 期望 ok=%v", tc.name, err, tc.ok)
		}
	}
	// Spec.Validate 必须级联 Requirements
	s := okSpec("with-req")
	s.Requirements = Requirements{Platform: "windows"}
	if s.Validate() == nil {
		t.Fatal("Spec.Validate 必须级联校验 Requirements")
	}
	// IsZero
	if !(Requirements{}.IsZero()) {
		t.Fatal("零值 Requirements 应 IsZero")
	}
	if (Requirements{MaxSampleHz: 99}).IsZero() {
		t.Fatal("非零 Requirements 不应 IsZero")
	}
}
