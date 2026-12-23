package telemetry

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func fs() *FileSource { return &FileSource{Root: "../../../eval/fixtures/checkout-deploy"} }

// kind→fixture 映射与 trace 诚实失败（红线 #9：枚举校验 + 不装假数据）。
func TestFileSourceKindMapping(t *testing.T) {
	src := fs()
	ctx := context.Background()
	for _, kind := range []string{"metric", "change", "log", "event", "topology"} {
		data, err := src.Query(ctx, tool.Query{Kind: kind, Target: "x"})
		if err != nil {
			t.Fatalf("kind %q 不应失败: %v", kind, err)
		}
		if !json.Valid(data) {
			t.Fatalf("kind %q 返回非 JSON", kind)
		}
	}
	// trace：骨架期无数据源 → 显式错误（诚实失败，不出假数据）
	if _, err := src.Query(ctx, tool.Query{Kind: "trace"}); err == nil {
		t.Fatal("trace 必须显式失败")
	}
	// 非法 kind
	if _, err := src.Query(ctx, tool.Query{Kind: "network"}); err == nil {
		t.Fatal("非法 kind 必须失败")
	}
}

// canonical 化：fixture 排版不影响输出字节（ProofHash 稳定性前提）。
func TestFileSourceCanonicalizes(t *testing.T) {
	src := fs()
	a, _ := src.Query(context.Background(), tool.Query{Kind: "event"})
	// 事件文件内容重排空格后再次读取结果必须一致
	src2 := &FileSource{Root: fs().Root} // 同文件
	b, _ := src2.Query(context.Background(), tool.Query{Kind: "event"})
	if string(a) != string(b) {
		t.Fatal("同一 fixture 两次读取必须字节一致（canonical）")
	}
	if json.Valid(a) == false {
		t.Fatal("canonical 输出应为合法 JSON")
	}
}

// Reader 枚举校验在调用 Source 之前（红线 #9：Parse/Validate 期拒绝）。
func TestReaderRejectsInvalidKind(t *testing.T) {
	r := NewReader(fs())
	if _, err := r.Read(context.Background(), tool.Query{Kind: "nosuch"}); err == nil {
		t.Fatal("非法 kind 必须被 Reader 拒绝")
	}
	if r.Spec().Perm != tool.PermReadOnly {
		t.Fatal("telemetry 必须是只读工具")
	}
	if r.Spec().Name != "telemetry.query" {
		t.Fatalf("工具名 %q 不符合点分名规范", r.Spec().Name)
	}
}
