package runbook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/tool"
	"github.com/wbkunlun/opsagent/internal/tool/telemetry"
)

func testReg() *tool.Registry {
	reg, _ := tool.NewRegistry(telemetry.NewReader(&telemetry.FileSource{Root: "eval/fixtures/checkout-deploy"}))
	return reg
}

const goodYAML = `
id: rb-test
service: checkout
trigger: p99 告警
steps:
  - action: observe
    tool: telemetry.query
    query: {kind: metric, target: checkout_http_p99_ms}
    claim: "p99 于 10:02 起跃升"
  - action: observe
    tool: telemetry.query
    query: {kind: change, target: checkout}
    claim: "10:01 发布 v1.8.2"
  - action: conclude
    conclusion: "p99 上升由 v1.8.2 发布引入"
    refs: ["{{obs.1.id}}", "{{obs.2.id}}"]
`

// 架构不变量⑩：Runbook 引用未注册工具被 Validate 拒绝。
func TestValidateRejectsUnregisteredTool(t *testing.T) {
	rb, err := Parse([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := rb.Validate(testReg()); err != nil {
		t.Fatalf("合法 runbook 不应报错: %v", err)
	}
	bad := goodYAML
	bad = replace(bad, "tool: telemetry.query", "tool: ghost.query", 1)
	rb2, err := Parse([]byte(bad))
	if err != nil {
		t.Fatal(err)
	}
	if err := rb2.Validate(testReg()); err == nil {
		t.Fatal("未注册工具必须被 Validate 拒绝")
	}
}

// 红线 #5：Parse 期 dry-bind——模板引用越界在解析期拒绝（运行前拦截）。
func TestParseDryBindRejectsOutOfRangeRef(t *testing.T) {
	bad := `
id: rb-bad
service: checkout
trigger: t
steps:
  - action: observe
    tool: telemetry.query
    query: {kind: metric, target: m}
    claim: c
  - action: conclude
    conclusion: x
    refs: ["{{obs.5.id}}"]
`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("dry-bind 必须在 Parse 期拒绝越界模板引用")
	}
	// 非法引用语法
	bad2 := replace(bad, "{{obs.5.id}}", "ref-007", 1)
	if _, err := Parse([]byte(bad2)); err == nil {
		t.Fatal("非法引用语法必须被拒绝")
	}
	// 无证据 conclude
	bad3 := replace(bad, `refs: ["{{obs.5.id}}"]`, "refs: []", 1)
	if _, err := Parse([]byte(bad3)); err == nil {
		t.Fatal("无证据 conclude 必须被 Parse 拒绝")
	}
}

// AsPlanner：完整步进产出具名观察与带 Claim 的引用。
func TestAsPlannerWalksSteps(t *testing.T) {
	rb, err := Parse([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	planner := AsPlanner(rb)
	snap := &rca.Snapshot{Incident: incident.Incident{ID: "I"}}
	// 用真实注册表+账本走三步（模拟引擎循环）
	reg := testReg()
	ledger := newLedger()
	for i := 0; i < 2; i++ {
		a, err := planner.Next(context.Background(), snap)
		if err != nil {
			t.Fatal(err)
		}
		oa, ok := a.(rca.ObserveAction)
		if !ok {
			t.Fatalf("第 %d 步应为 observe", i+1)
		}
		rd, _ := reg.Get(oa.Tool)
		data, _ := rd.Read(context.Background(), oa.Query)
		_, _ = ledger.Append(oa.Tool, oa.Query, data)
	}
	a, err := planner.Next(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	ca, ok := a.(rca.ConcludeAction)
	if !ok {
		t.Fatal("第三步应为 conclude")
	}
	refs := ca.Diag.Refs()
	if refs[0].ObsID != "obs_0001" || refs[1].ObsID != "obs_0002" {
		t.Fatalf("引用渲染错误: %+v", refs)
	}
	if refs[0].Claim == "" || refs[1].Claim == "" {
		t.Fatal("引用 Claim 必须回填观察步 claim")
	}
	// 步尽再取 → 显式错误（诚实失败）
	if _, err := planner.Next(context.Background(), snap); err == nil {
		t.Fatal("步尽而未 conclude 必须报错")
	}
}

// selftest 反例路径：字面引用通过 Parse，但引擎 Resolve 会拒绝。
func TestLiteralRefPassesParseButEngineRejects(t *testing.T) {
	bad := `
id: rb-selftest-bad
service: checkout
trigger: t
steps:
  - action: observe
    tool: telemetry.query
    query: {kind: metric, target: m}
    claim: c
  - action: conclude
    conclusion: "幻觉结论"
    refs: ["obs_9999"]
    fallback_claim: "引用了不存在的观察"
`
	rb, err := Parse([]byte(bad))
	if err != nil {
		t.Fatalf("字面引用应通过 Parse（引擎层拒绝）: %v", err)
	}
	planner := AsPlanner(rb)
	snap := &rca.Snapshot{}
	if _, err := planner.Next(context.Background(), snap); err != nil { // observe
		t.Fatal(err)
	}
	a, err := planner.Next(context.Background(), snap) // conclude
	if err != nil {
		t.Fatal(err)
	}
	if ca := a.(rca.ConcludeAction); ca.Diag.Refs()[0].ObsID != "obs_9999" {
		t.Fatalf("字面引用应原样传递: %+v", ca.Diag.Refs())
	}
}

// —— 最小引擎循环桩（避免 import cycle 的独立实现） ——

type miniLedger struct {
	n   int
	ids []string
}

func newLedger() *miniLedger { return &miniLedger{} }

func (l *miniLedger) Append(_ string, _ tool.Query, _ json.RawMessage) (string, error) {
	l.n++
	id := obsID(l.n)
	l.ids = append(l.ids, id)
	return id, nil
}

func replace(s, old, replacement string, n int) string {
	out := ""
	idx := 0
	for i := 0; i < n; i++ {
		pos := indexOf(s[idx:], old)
		if pos < 0 {
			return s
		}
		out += s[idx:idx+pos] + replacement
		idx += pos + len(old)
	}
	return out + s[idx:]
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
