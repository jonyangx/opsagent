package hostprobe

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func okSpec(name string) tool.Spec {
	return tool.Spec{Name: name, Desc: "test", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}}
}

type fakeProbe struct {
	spec     tool.Spec
	checks   int
	checkErr error
	reads    int
	data     string
}

func (f *fakeProbe) Spec() tool.Spec               { return f.spec }
func (f *fakeProbe) Check(_ context.Context) error { f.checks++; return f.checkErr }
func (f *fakeProbe) Collect(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	f.reads++
	return json.RawMessage(f.data), nil
}

// 不变量：注册表拒绝 nil / 非法 Spec / 重名（语义对齐 tool.NewRegistry）。
func TestRegistryRejects(t *testing.T) {
	if _, err := NewRegistry(nil); err == nil {
		t.Fatal("nil probe 必须被拒绝")
	}
	bad := &fakeProbe{spec: okSpec("b")}
	bad.spec.Perm = "root" // 非法权限级别
	if _, err := NewRegistry(bad); err == nil {
		t.Fatal("非法权限级别必须被拒绝")
	}
	bad2 := &fakeProbe{spec: okSpec("c")}
	bad2.spec.Requirements = tool.Requirements{Platform: "windows"}
	if _, err := NewRegistry(bad2); err == nil {
		t.Fatal("非法 Requirements 必须被拒绝")
	}
	if _, err := NewRegistry(&fakeProbe{spec: okSpec("x")}, &fakeProbe{spec: okSpec("x")}); err == nil {
		t.Fatal("重名探针必须被拒绝")
	}
}

// 注册表基础行为：Get/Specs/Readers 确定性（注册序）。
func TestRegistryGetSpecsReaders(t *testing.T) {
	reg, err := NewRegistry(&fakeProbe{spec: okSpec("a.p")}, &fakeProbe{spec: okSpec("b.p")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("a.p"); !ok {
		t.Fatal("a.p 应已注册")
	}
	specs := reg.Specs()
	if len(specs) != 2 || specs[0].Name != "a.p" || specs[1].Name != "b.p" {
		t.Fatalf("Specs 顺序必须确定: %+v", specs)
	}
	readers := reg.Readers()
	if len(readers) != 2 || readers[0].Spec().Name != "a.p" {
		t.Fatalf("Readers 顺序必须与注册序一致: %+v", readers)
	}
}

// 不变量 1：预检失败 → Read 显式错误，Collect 零执行。
func TestReaderPreflightFailureBlocksCollect(t *testing.T) {
	p := &fakeProbe{spec: okSpec("p"), checkErr: errors.New("kernel too old")}
	rd := NewReader(p)
	if _, err := rd.Read(context.Background(), tool.Query{Kind: "host", Target: "cpu"}); err == nil {
		t.Fatal("预检失败 Read 必须显式报错")
	}
	if p.reads != 0 {
		t.Fatalf("预检失败 Collect 不得执行（实得 %d）", p.reads)
	}
}

// 不变量 2：Check 全生命周期恰好一次（两次 Read 一次预检）。
func TestReaderCheckCached(t *testing.T) {
	p := &fakeProbe{spec: okSpec("p"), data: `{"ok":true}`}
	rd := NewReader(p)
	for i := 0; i < 2; i++ {
		data, err := rd.Read(context.Background(), tool.Query{Kind: "host", Target: "cpu"})
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != `{"ok":true}` {
			t.Fatalf("Collect 结果应透传: %s", data)
		}
	}
	if p.checks != 1 {
		t.Fatalf("两次 Read 只应预检一次（实得 %d）", p.checks)
	}
}

// 非法 query kind 在 Read 层拒绝（与 telemetry.Reader 同语义）。
func TestReaderRejectsInvalidKind(t *testing.T) {
	p := &fakeProbe{spec: okSpec("p")}
	rd := NewReader(p)
	if _, err := rd.Read(context.Background(), tool.Query{Kind: "bogus", Target: "cpu"}); err == nil {
		t.Fatal("非法 kind 必须拒绝")
	}
}
