package flamegraph

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wbkunlun/opsagent/internal/tool"
)

const foldedInput = `root;handle_request;json_encode 620
root;handle_request;db_query 180
root;gc_pause 120
root;handle_request;render 60
root;other 20
`

func TestParseFolded(t *testing.T) {
	samples, err := ParseFolded(foldedInput)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 5 {
		t.Fatalf("应解析 5 条样本，实得 %d", len(samples))
	}
	if samples[0].Count != 620 || samples[0].Frames[2] != "json_encode" {
		t.Fatalf("首样本不符: %+v", samples[0])
	}
}

func TestParseFoldedErrors(t *testing.T) {
	for name, in := range map[string]string{
		"缺计数":   "a;b\n",
		"非法计数":  "a;b xyz\n",
		"零计数":   "a;b 0\n",
		"负计数":   "a;b -3\n",
		"空栈帧":   "a;;b 5\n",
		"纯空白计数": "a;b   \n",
		"空输入":   "\n  \n",
	} {
		if _, err := ParseFolded(in); err == nil {
			t.Fatalf("%s 必须显式报错", name)
		}
	}
}

func TestAggregateDeterministicShape(t *testing.T) {
	samples, err := ParseFolded(foldedInput)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := Aggregate("folded", "count", samples)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Aggregate("folded", "count", samples)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := p1.MarshalJSON()
	b2, _ := p2.MarshalJSON()
	if string(b1) != string(b2) {
		t.Fatal("两次聚合必须字节级一致（确定性）")
	}
	if p1.Total != 1000 {
		t.Fatalf("总数应为 1000，实得 %d", p1.Total)
	}
	// 唯一根 root（全部栈同前缀），children 按字典序：gc_pause < handle_request < other
	if len(p1.Roots) != 1 || p1.Roots[0].Frame != "root" {
		t.Fatalf("应只有一个根 root，实得 %d 个", len(p1.Roots))
	}
	root := p1.Roots[0]
	if root.Total != 1000 || root.Self != 0 {
		t.Fatalf("root 节点数值不符: total=%d self=%d", root.Total, root.Self)
	}
	if root.Children[0].Frame != "gc_pause" || root.Children[2].Frame != "other" {
		t.Fatalf("children 排序不符: %v", root.Children)
	}
	var hr *Node
	for _, n := range root.Children {
		if n.Frame == "handle_request" {
			hr = n
		}
	}
	if hr == nil || hr.Total != 860 || hr.Self != 0 {
		t.Fatalf("handle_request 数值不符: %+v", hr)
	}
	// top1 = json_encode 栈 620，top 按 count 降序
	if p1.Top[0].Stack != "root;handle_request;json_encode" || p1.Top[0].Count != 620 {
		t.Fatalf("top1 不符: %+v", p1.Top[0])
	}
	for i := 1; i < len(p1.Top); i++ {
		if lessTop(p1.Top[i-1], p1.Top[i]) {
			continue
		}
		t.Fatalf("top 排序不符: %+v", p1.Top)
	}
}

func TestAggregateTopKTruncation(t *testing.T) {
	// 7 条不同栈 → top 截断为 5
	var b strings.Builder
	for i := 0; i < 7; i++ {
		b.WriteString("root;fn" + strings.Repeat("x", i) + " " + "1\n")
	}
	samples, err := ParseFolded(b.String())
	if err != nil {
		t.Fatal(err)
	}
	p, err := Aggregate("folded", "count", samples)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Top) != topK {
		t.Fatalf("top 应截断为 %d，实得 %d", topK, len(p.Top))
	}
}

func TestAggregateErrors(t *testing.T) {
	if _, err := Aggregate("folded", "count", nil); err == nil {
		t.Fatal("空样本必须报错")
	}
	if _, err := Aggregate("folded", "count", []Sample{{Frames: nil, Count: 1}}); err == nil {
		t.Fatal("缺栈帧必须报错")
	}
	if _, err := Aggregate("folded", "count", []Sample{{Frames: []string{"a"}, Count: 0}}); err == nil {
		t.Fatal("非正计数必须报错")
	}
}

func TestFixtureProbe(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "profile")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.folded"), []byte(foldedInput), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewFixtureProbe(root)
	if err := p.Check(context.Background()); err != nil {
		t.Fatalf("Check 应通过: %v", err)
	}
	spec := p.Spec()
	if spec.Name != "flamegraph.analyze" || spec.Perm != tool.PermReadOnly || !spec.Requirements.IsZero() {
		t.Fatalf("Spec 不符: %+v", spec)
	}

	data, err := p.Collect(context.Background(), tool.Query{Kind: "profile", Target: "cpu"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	// canonical/确定性关键形态断言：字段序固定、source/units/total、top1
	if !strings.Contains(out, `"source":"folded"`) || !strings.Contains(out, `"units":"count"`) || !strings.Contains(out, `"total":1000`) {
		t.Fatalf("输出形态不符: %s", out)
	}
	if !strings.Contains(out, `"stack":"root;handle_request;json_encode","count":620`) {
		t.Fatalf("top1 不符: %s", out)
	}
	// 两次调用字节级一致
	data2, err := p.Collect(context.Background(), tool.Query{Kind: "profile", Target: "cpu"})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(data2) {
		t.Fatal("两次采集必须字节级一致")
	}
}

func TestFixtureProbeErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "profile"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := NewFixtureProbe(root)

	if _, err := p.Collect(context.Background(), tool.Query{Kind: "host", Target: "cpu"}); err == nil {
		t.Fatal("kind!=profile 必须拒绝")
	}
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "profile"}); err == nil {
		t.Fatal("缺 target 必须拒绝")
	}
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "profile", Target: "cpu"}); err == nil {
		t.Fatal("缺 folded 文件必须显式报错")
	}
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "profile", Target: "cpu", Filter: map[string]string{"format": "xml"}}); err == nil {
		t.Fatal("非法 format 必须拒绝")
	}
	// 坏 folded 内容
	if err := os.WriteFile(filepath.Join(root, "profile", "cpu.folded"), []byte("bad line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Collect(context.Background(), tool.Query{Kind: "profile", Target: "cpu"}); err == nil {
		t.Fatal("坏 folded 内容必须显式报错")
	}
	// Check：目录不存在
	if err := NewFixtureProbe(t.TempDir()).Check(context.Background()); err == nil {
		t.Fatal("缺 profile 目录 Check 必须失败")
	}
}
