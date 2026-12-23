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
	for _, k := range []string{"metric", "log", "trace", "event", "topology", "change"} {
		if !(Query{Kind: k}).ValidKind() {
			t.Fatalf("kind %q 应合法", k)
		}
	}
	if (Query{Kind: "network"}).ValidKind() {
		t.Fatal("未知 kind 必须拒绝")
	}
}
