package llmplanner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/runbook"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
	"github.com/wbkunlun/opsagent/internal/tool/telemetry"
)

func clk() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC)
	return func() time.Time { return t }
}

func snap() *rca.Snapshot {
	return &rca.Snapshot{
		Incident: incident.Incident{ID: "INC-T", Service: "checkout", Severity: incident.SeverityHigh, Title: "p99 告警"},
		Tools:    []tool.Spec{{Name: "telemetry.query", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}}},
		Budget:   rca.Budget{MaxSteps: 6},
	}
}

func mustStub(t *testing.T, name string) *StubClient {
	t.Helper()
	c, err := NewStubClient(filepath.Join("..", "..", "eval", "cases", "stubs", name))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type oneShotPlanner struct {
	act rca.Action
	err error
}

func (p *oneShotPlanner) Next(context.Context, *rca.Snapshot) (rca.Action, error) {
	return p.act, p.err
}

// 正例：三步桩 → Observe/Observe/Conclude，引用 obs_0001/0002，审计链完整。
func TestStubGoldenPath(t *testing.T) {
	dir := t.TempDir()
	audit := &store.JSONLStore{Dir: dir}
	p := New(mustStub(t, "checkout-script.yaml"), Config{
		Fallback: &oneShotPlanner{act: rca.ObserveAction{}},
		Audit:    audit, RunID: "golden", Now: clk(),
	})
	ctx := context.Background()
	a1, err := p.Next(ctx, snap())
	if err != nil {
		t.Fatal(err)
	}
	oa, ok := a1.(rca.ObserveAction)
	if !ok || oa.Tool != "telemetry.query" || oa.Query.Kind != "metric" {
		t.Fatalf("第一步应为 observe metric: %#v", a1)
	}
	a2, _ := p.Next(ctx, snap())
	oa2, ok := a2.(rca.ObserveAction)
	if !ok || oa2.Query.Kind != "change" {
		t.Fatalf("第二步应为 observe change: %#v", a2)
	}
	a3, _ := p.Next(ctx, snap())
	ca, ok := a3.(rca.ConcludeAction)
	if !ok {
		t.Fatalf("第三步应为 conclude: %#v", a3)
	}
	if len(ca.Diag.Refs()) != 2 || ca.Diag.Refs()[0].ObsID != "obs_0001" || ca.Diag.Refs()[1].ObsID != "obs_0002" {
		t.Fatalf("引用错误: %+v", ca.Diag.Refs())
	}
	if !strings.Contains(ca.Diag.Conclusion(), "v1.8.2") {
		t.Fatal("结论必须含根因 token")
	}
	// 桩耗尽后继续要 → 诚实错误
	if _, err := p.Next(ctx, snap()); !errors.Is(err, ErrScriptExhausted) {
		t.Fatalf("脚本耗尽应显式报错: %v", err)
	}
	// 审计链完整：3 条 llm_step
	if err := store.Verify(audit.EventPath("golden")); err != nil {
		t.Fatalf("审计验链失败: %v", err)
	}
	evs, _, _, _ := store.LoadEvents(audit.EventPath("golden"))
	steps := 0
	for _, e := range evs {
		if e.Kind == "llm_step" {
			steps++
		}
	}
	if steps != 3 {
		t.Fatalf("llm_step 应 3 条，实得 %d", steps)
	}
}

// 反例形状全覆盖：每类非法响应在同一次决策内被确定性拒绝后重试恢复。
func TestInvalidShapesRecovered(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{"text-only 吐正文", `
responses:
  - {text: "结论是 v1.8.2（但没调工具）", stop_reason: end_turn}
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"max_tokens 截断", `
responses:
  - {stop_reason: max_tokens, text: "我觉"}
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"query.kind 非法", `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: network, target: m}}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"引用未注册工具", `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: ghost.query, query: {kind: metric, target: m}}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"conclude 无引用", `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: conclude, args: {conclusion: "幻觉结论", refs: []}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"多 tool-call", `
responses:
  - stop_reason: tool_use
    tool_calls:
      - {id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}
      - {id: c2, name: observe, args: {tool: telemetry.query, query: {kind: log, target: m}}}
  - stop_reason: tool_use
    tool_calls: [{id: c3, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"缺 call id", `
responses:
  - stop_reason: tool_use
    tool_calls: [{name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"未知工具名", `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: deploy_now, args: {}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"args 类型不符", `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: 42, query: {kind: metric, target: m}}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "script.yaml")
			if err := writeFile(path, tc.yaml); err != nil {
				t.Fatal(err)
			}
			p := New(mustLoad(t, path), Config{
				Fallback:   &oneShotPlanner{err: errors.New("fallback 不应被触达")},
				MaxInvalid: 3, Now: clk(),
			})
			a, err := p.Next(context.Background(), snap())
			if err != nil {
				t.Fatalf("非法形状应被拒绝并恢复，不得外泄错误: %v", err)
			}
			if _, ok := a.(rca.ObserveAction); !ok {
				t.Fatalf("恢复后应为 observe: %#v", a)
			}
		})
	}
}

// 连续 MaxInvalid 次非法 → sticky 降级：本 planner 从此恒等价 Fallback。
func TestDegradeAfterConsecutiveInvalid(t *testing.T) {
	dir := t.TempDir()
	audit := &store.JSONLStore{Dir: dir}
	fallback := &oneShotPlanner{act: rca.RequestMaterialAction{Need: "发布单", Why: "确认时间线"}}
	s := `
responses:
  - {text: a, stop_reason: end_turn}
  - {text: b, stop_reason: end_turn}
  - {text: c, stop_reason: end_turn}
  - {text: d, stop_reason: end_turn}
`
	path := filepath.Join(dir, "script.yaml")
	if err := writeFile(path, s); err != nil {
		t.Fatal(err)
	}
	p := New(mustLoad(t, path), Config{Fallback: fallback, Audit: audit, RunID: "deg", MaxInvalid: 3, Now: clk()})
	a, err := p.Next(context.Background(), snap())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.(rca.RequestMaterialAction); !ok {
		t.Fatalf("降级后应产出 fallback 决策: %#v", a)
	}
	// 第二次仍走 fallback（sticky），且桩不再被消费
	a2, _ := p.Next(context.Background(), snap())
	if _, ok := a2.(rca.RequestMaterialAction); !ok {
		t.Fatalf("降级必须 sticky: %#v", a2)
	}
	if err := store.Verify(audit.EventPath("deg")); err != nil {
		t.Fatalf("审计验链失败: %v", err)
	}
	evs, _, _, _ := store.LoadEvents(audit.EventPath("deg"))
	degrades := 0
	for _, e := range evs {
		if e.Kind == "llm_degrade" {
			degrades++
		}
	}
	if degrades != 1 {
		t.Fatalf("llm_degrade 应恰好 1 条，实得 %d", degrades)
	}
}

// Client 错误 → 立即降级（网络/超时路径），错误文本脱敏入审计。
func TestClientErrorDegradesWithRedaction(t *testing.T) {
	dir := t.TempDir()
	audit := &store.JSONLStore{Dir: dir}
	errClient := errClient{msg: `Post "https://api.example.com/v1": api_key=sk-secret999 timeout`}
	p := New(errClient, Config{
		Fallback: &oneShotPlanner{act: rca.RequestMaterialAction{Need: "n", Why: "w"}},
		Audit:    audit, RunID: "cerr", Now: clk(),
	})
	if _, err := p.Next(context.Background(), snap()); err != nil {
		t.Fatal(err)
	}
	evs, _, _, _ := store.LoadEvents(audit.EventPath("cerr"))
	found := false
	for _, e := range evs {
		if e.Kind == "llm_degrade" {
			found = true
			if strings.Contains(e.Note, "sk-secret999") {
				t.Fatal("审计事件泄漏未脱敏凭证")
			}
			if !strings.Contains(e.Note, "api_key=REDACTED") {
				t.Fatalf("脱敏标记缺失: %s", e.Note)
			}
		}
	}
	if !found {
		t.Fatal("缺 llm_degrade 事件")
	}
}

// Redact 单元形状。
func TestRedact(t *testing.T) {
	in := `Authorization: Bearer abc123 api_key = "k9" 普通文本 token: ttt`
	out := Redact(in)
	for _, leak := range []string{"abc123", "k9", "ttt"} {
		if strings.Contains(out, leak) {
			t.Fatalf("泄漏 %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "普通文本") {
		t.Fatal("不应误伤非敏感内容")
	}
}

// 依赖边界：Client 为 nil / Fallback 为 nil / Now 为 nil → 构造即 panic（确定性红线）。
func TestNewRejectsNilConfig(t *testing.T) {
	mustPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s 应 panic", name)
			}
		}()
		f()
	}
	mustPanic("nil client", func() { New(nil, Config{Fallback: &oneShotPlanner{}, Now: clk()}) })
	mustPanic("nil fallback", func() { New(mustStub(t, "checkout-script.yaml"), Config{Now: clk()}) })
	mustPanic("nil now", func() {
		New(mustStub(t, "checkout-script.yaml"), Config{Fallback: &oneShotPlanner{}})
	})
}

// request_material 正例映射（决策自治：索料留痕）。
func TestRequestMaterialMapped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.yaml")
	if err := writeFile(path, `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: request_material, args: {need: "ordersvc 发布单", why: "确认变更时间线", evidence_ids: []}}]`); err != nil {
		t.Fatal(err)
	}
	p := New(mustLoad(t, path), Config{Fallback: &oneShotPlanner{}, Now: clk()})
	a, err := p.Next(context.Background(), snap())
	if err != nil {
		t.Fatal(err)
	}
	rma, ok := a.(rca.RequestMaterialAction)
	if !ok || rma.Need != "ordersvc 发布单" {
		t.Fatalf("索料映射错误: %#v", a)
	}
}

// Prompt 构建可序列化且含事实与工具目录（真客户端适配时契约不变）。
func TestPromptSerializable(t *testing.T) {
	p := New(mustStub(t, "checkout-script.yaml"), Config{Fallback: &oneShotPlanner{}, Now: clk()})
	s := snap()
	s.Entries = nil
	prompt := p.buildPrompt(s)
	b, err := json.Marshal(prompt)
	if err != nil || len(b) == 0 {
		t.Fatalf("Prompt 应可序列化: %v", err)
	}
	if !strings.Contains(prompt.User, "telemetry.query") || !strings.Contains(prompt.User, "INC-T") {
		t.Fatalf("Prompt 应含事实与工具目录: %s", prompt.User)
	}
	if len(prompt.Tools) != 3 {
		t.Fatalf("工具目录应恰三个密封 Action: %d", len(prompt.Tools))
	}
}

// —— 测试辅助 ——

type errClient struct{ msg string }

func (c errClient) Complete(context.Context, Prompt) (Response, error) {
	return Response{}, errors.New(c.msg)
}

func mustLoad(t *testing.T, path string) *StubClient {
	t.Helper()
	c, err := NewStubClient(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

// 桩脚本加载边角：缺文件/坏 YAML/空脚本 → 显式错误。
func TestStubLoaderErrors(t *testing.T) {
	if _, err := NewStubClient(filepath.Join("..", "..", "eval", "cases", "stubs", "no-such-script.yaml")); err == nil {
		t.Fatal("缺文件必须报错")
	}
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := writeFile(bad, "responses: [ {broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStubClient(bad); err == nil {
		t.Fatal("坏 YAML 必须报错")
	}
	empty := filepath.Join(dir, "empty.yaml")
	if err := writeFile(empty, "responses: []"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStubClient(empty); err == nil {
		t.Fatal("空脚本必须报错")
	}
}

// 桩耗尽外泄语义：单响应脚本第二次决策返回 ErrScriptExhausted（不吞进降级）。
func TestScriptExhaustedPropagates(t *testing.T) {
	dir := t.TempDir()
	audit := &store.JSONLStore{Dir: dir}
	path := filepath.Join(dir, "one.yaml")
	if err := writeFile(path, `
responses:
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`); err != nil {
		t.Fatal(err)
	}
	p := New(mustLoad(t, path), Config{Fallback: &oneShotPlanner{err: errors.New("不应触达")}, Audit: audit, RunID: "x", Now: clk()})
	if _, err := p.Next(context.Background(), snap()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Next(context.Background(), snap()); !errors.Is(err, ErrScriptExhausted) {
		t.Fatalf("耗尽必须显式外泄: %v", err)
	}
}

// 端到端降级一致性：全非法桩 + runbook 兜底 → 引擎级结论与既有绿路径一致
// （同一结论/同一引用/同一根因 token——降级绿路径不变的最终保证，验收清单项）。
func TestDegradeToRunbookMatchesGreenPath(t *testing.T) {
	dir := t.TempDir()
	reg, err := tool.NewRegistry(telemetry.NewReader(&telemetry.FileSource{
		Root: filepath.Join("..", "..", "eval", "fixtures", "checkout-deploy"),
	}))
	if err != nil {
		t.Fatal(err)
	}
	fbrb, err := runbook.LoadFile(filepath.Join("..", "..", "runbooks", "checkout-latency.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "all-bad.yaml")
	if err := writeFile(bad, `
responses:
  - {text: a, stop_reason: end_turn}
  - {text: b, stop_reason: end_turn}
  - {text: c, stop_reason: end_turn}`); err != nil {
		t.Fatal(err)
	}
	planner := New(mustLoad(t, bad), Config{
		Fallback: runbook.AsPlanner(fbrb), MaxInvalid: 2, Now: clk(),
	})
	inc := incident.Incident{ID: "INC-1001", Service: "checkout", Severity: incident.SeverityHigh, Title: "checkout p99 告警（合成演练数据）"}
	sess := rca.NewSession(inc, reg, tool.NewGate(tool.AutonomyInvestigate), planner,
		rca.Budget{MaxSteps: 6, MaxToolErrors: 1}, clk())
	res, rerr := sess.Run(context.Background())
	if rerr != nil || res == nil || res.Diagnosis == nil {
		t.Fatalf("降级后引擎应产出与绿路径一致的诊断: %v", rerr)
	}
	if !strings.Contains(res.Diagnosis.Conclusion(), "v1.8.2") {
		t.Fatalf("降级结论必须含根因 token: %s", res.Diagnosis.Conclusion())
	}
	refs := res.Diagnosis.Refs()
	if len(refs) != 2 || refs[0].ObsID != "obs_0001" || refs[1].ObsID != "obs_0002" {
		t.Fatalf("降级引用应与绿路径一致: %+v", refs)
	}
	if err := res.Ledger.Verify(); err != nil {
		t.Fatalf("降级轨迹账本必须完整: %v", err)
	}
}

// 独立审查修复：规格 §5.2 缺口——refusal / 空响应两形状单列。
func TestInvalidShapesRefusalAndEmpty(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{"refusal 附带文本", `
responses:
  - {text: "无法协助", stop_reason: refusal}
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"空响应", `
responses:
  - {stop_reason: end_turn}
  - stop_reason: tool_use
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"截断响应携带 tool-call 必须拒绝", `
responses:
  - stop_reason: max_tokens
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
		{"refusal 携带 tool-call 必须拒绝", `
responses:
  - stop_reason: refusal
    tool_calls: [{id: c1, name: conclude, args: {conclusion: "c", refs: [{obs_id: obs_0001, claim: "x"}]}}]
  - stop_reason: tool_use
    tool_calls: [{id: c2, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.yaml")
			if err := writeFile(path, tc.yaml); err != nil {
				t.Fatal(err)
			}
			p := New(mustLoad(t, path), Config{
				Fallback:   &oneShotPlanner{err: errors.New("fallback 不应被触达")},
				MaxInvalid: 3, Now: clk(),
			})
			a, err := p.Next(context.Background(), snap())
			if err != nil {
				t.Fatalf("非法形状应拒绝并恢复: %v", err)
			}
			if _, ok := a.(rca.ObserveAction); !ok {
				t.Fatalf("恢复后应为 observe: %#v", a)
			}
		})
	}
}

// 独立审查修复：桩 error 槽（YAML error: 字段）→ Complete 返回错误 → 降级。
func TestStubErrorSlotTriggersDegrade(t *testing.T) {
	dir := t.TempDir()
	audit := &store.JSONLStore{Dir: dir}
	path := filepath.Join(dir, "err-slot.yaml")
	if err := writeFile(path, `
responses:
  - stop_reason: tool_use
    error: "gateway timeout 504"
    tool_calls: [{id: c1, name: observe, args: {tool: telemetry.query, query: {kind: metric, target: m}}}]`); err != nil {
		t.Fatal(err)
	}
	p := New(mustLoad(t, path), Config{
		Fallback: &oneShotPlanner{act: rca.RequestMaterialAction{Need: "n", Why: "w"}},
		Audit:    audit, RunID: "errslot", Now: clk(),
	})
	a, err := p.Next(context.Background(), snap())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.(rca.RequestMaterialAction); !ok {
		t.Fatalf("error 槽应触发降级: %#v", a)
	}
	evs, _, _, _ := store.LoadEvents(audit.EventPath("errslot"))
	degrades := 0
	for _, e := range evs {
		if e.Kind == "llm_degrade" {
			degrades++
			if !strings.Contains(e.Note, "gateway timeout 504") {
				t.Fatalf("降级原因应含网关错误: %s", e.Note)
			}
		}
	}
	if degrades != 1 {
		t.Fatalf("llm_degrade 应 1 条，实得 %d", degrades)
	}
}

// 独立审查修复：降级 sticky 后桩不再被消费（Remaining 断言救活死代码）。
func TestDegradeStickyDoesNotConsumeStub(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.yaml")
	if err := writeFile(path, `
responses:
  - {text: a, stop_reason: end_turn}
  - {text: b, stop_reason: end_turn}
  - {text: c, stop_reason: end_turn}
  - {text: d, stop_reason: end_turn}`); err != nil {
		t.Fatal(err)
	}
	stub := mustLoad(t, path)
	p := New(stub, Config{
		Fallback:   &oneShotPlanner{act: rca.RequestMaterialAction{Need: "n", Why: "w"}},
		MaxInvalid: 2, Now: clk(),
	})
	if _, err := p.Next(context.Background(), snap()); err != nil {
		t.Fatal(err)
	}
	consumedAfterDegrade := 4 - stub.Remaining()
	if _, err := p.Next(context.Background(), snap()); err != nil {
		t.Fatal(err)
	}
	if 4-stub.Remaining() != consumedAfterDegrade {
		t.Fatal("降级 sticky 后不得再消费桩脚本")
	}
}
