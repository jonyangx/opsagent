package rca

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
)

func clock() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC)
	return func() time.Time { return t }
}

type stubReader struct{}

func (stubReader) Spec() tool.Spec {
	return tool.Spec{Name: "t.q", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}}
}
func (stubReader) Read(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}

type badReader struct{ perm tool.PermLevel }

func (b badReader) Spec() tool.Spec {
	return tool.Spec{Name: "bad.q", Perm: b.perm, Fallback: tool.Fallback{OnError: "abort"}}
}
func (badReader) Read(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	return nil, errors.New("should not be called")
}

type scriptedPlanner struct{ actions []Action }

func (p *scriptedPlanner) Next(_ context.Context, _ *Snapshot) (Action, error) {
	if len(p.actions) == 0 {
		return nil, errors.New("planner exhausted")
	}
	a := p.actions[0]
	p.actions = p.actions[1:]
	return a, nil
}

func inc() incident.Incident {
	return incident.Incident{ID: "INC-T", Service: "checkout", Severity: incident.SeverityHigh}
}

func newReg(t *testing.T, rs ...tool.Reader) *tool.Registry {
	t.Helper()
	reg, err := tool.NewRegistry(rs...)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// 架构不变量⑥：引用未入账 ObsID 的 Conclude 被引擎拒绝（幻觉结论在此被拒）。
func TestSessionRejectsHallucinatedConclude(t *testing.T) {
	diag, _ := evidence.NewDiagnosis("假结论", []evidence.Ref{{ObsID: "obs_9999", Claim: "幻觉"}}, nil)
	reg := newReg(t, stubReader{})
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate),
		&scriptedPlanner{actions: []Action{ConcludeAction{Diag: diag}}}, Budget{MaxSteps: 5}, clock())
	res, err := s.Run(context.Background())
	if err == nil {
		t.Fatal("幻觉结论必须被引擎拒绝")
	}
	if res.Diagnosis != nil {
		t.Fatal("被拒结论不得作为 Result.Diagnosis 产出")
	}
}

// 架构不变量⑦：预算耗尽 → Diagnosis 诚实为 nil（不出假结论）。
func TestSessionBudgetExhaustedHonestNil(t *testing.T) {
	reg := newReg(t, stubReader{})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 2}, clock())
	res, err := s.Run(context.Background())
	if !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("期望 ErrBudgetExhausted，实得 %v", err)
	}
	if res.Diagnosis != nil {
		t.Fatal("预算耗尽必须产出 nil 诊断（诚实失败）")
	}
	if res.Steps != 2 {
		t.Fatalf("步数应为 2，实得 %d", res.Steps)
	}
}

// 架构不变量⑧：未注册工具被引擎拒绝（planner 调不到注册表外的东西）。
func TestSessionRejectsUnregisteredTool(t *testing.T) {
	reg := newReg(t, stubReader{})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "ghost.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock())
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrUnregisteredTool) {
		t.Fatalf("期望 ErrUnregisteredTool，实得 %v", err)
	}
}

// 架构不变量⑨：Gate 拒绝是调用期防线 + gate_deny 事件进审计流。
func TestSessionGateDenyAudited(t *testing.T) {
	dir := t.TempDir()
	reg := newReg(t, badReader{perm: tool.PermWriteAuto}) // spec 声明写权限的"Reader"
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "bad.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock()).
		WithAudit(&store.JSONLStore{Dir: dir}, "run-gate")
	_, err := s.Run(context.Background())
	if err == nil || !contains(err.Error(), "gate 拒绝") {
		t.Fatalf("investigate 档位必须拒绝写权限工具: %v", err)
	}
	evPath := filepath.Join(dir, "run-gate.events.jsonl")
	if verr := store.Verify(evPath); verr != nil {
		t.Fatalf("gate_deny 事件链验证失败: %v", verr)
	}
	data, _ := os.ReadFile(evPath)
	if !contains(string(data), `"gate_deny"`) {
		t.Fatal("审计流必须含 gate_deny 事件")
	}
}

// RequestMaterial 落账本行与审计事件、继续循环（决策自治，执行收敛）。
func TestSessionRequestMaterialContinues(t *testing.T) {
	reg := newReg(t, stubReader{})
	obs := ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}}
	p := &scriptedPlanner{actions: []Action{
		RequestMaterialAction{Need: "ordersvc 发布单", Why: "确认变更时间线", EvidenceIDs: []string{}},
		obs,
		ConcludeAction{}, // 占位，下面补
	}}
	// planner 需要引用 obs_0001 的真实结论
	diag, _ := evidence.NewDiagnosis("结论",
		[]evidence.Ref{{ObsID: "obs_0001", Claim: "p99 跃升"}}, []string{"未验证 ordersvc"})
	p.actions[2] = ConcludeAction{Diag: diag}
	dir := t.TempDir()
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock()).
		WithAudit(&store.JSONLStore{Dir: dir}, "run-mat")
	res, err := s.Run(context.Background())
	if err != nil || res.Diagnosis == nil {
		t.Fatalf("material_request 后应继续至结论: %v", err)
	}
	if len(res.Ledger.Entries()) != 3 { // material_request + observe + conclude
		t.Fatalf("账本行数应为 3，实得 %d", len(res.Ledger.Entries()))
	}
}

// 工具失败走 Fallback：skip 容忍后继续至结论；abort 立即失败。
func TestSessionToolFallback(t *testing.T) {
	diag, _ := evidence.NewDiagnosis("结论", []evidence.Ref{{ObsID: "obs_0001", Claim: "成功的观察"}}, nil)

	// skip：第一次失败被容忍，第二次成功，正常得出结论
	regSkip := newReg(t, &flakyStub{fallback: "skip"})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "f.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ObserveAction{Tool: "f.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ConcludeAction{Diag: diag},
	}}
	s := NewSession(inc(), regSkip, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5, MaxToolErrors: 2}, clock())
	res, err := s.Run(context.Background())
	if err != nil || res.Diagnosis == nil {
		t.Fatalf("skip 回退后应继续至结论: %v", err)
	}

	// abort：第一次失败立即终止
	regAbort := newReg(t, &flakyStub{fallback: "abort"})
	p2 := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "f.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ConcludeAction{Diag: diag},
	}}
	s2 := NewSession(inc(), regAbort, tool.NewGate(tool.AutonomyInvestigate), p2, Budget{MaxSteps: 5}, clock())
	if _, err := s2.Run(context.Background()); err == nil || !contains(err.Error(), "tool f.q 失败") {
		t.Fatalf("abort 回退应立即失败: %v", err)
	}
}

type errStub struct{ fallback string }

func (e errStub) Spec() tool.Spec {
	fb := e.fallback
	if fb == "" {
		fb = "abort"
	}
	return tool.Spec{Name: "e.q", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: fb}}
}
func (e errStub) Read(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	return nil, errors.New("boom")
}

// flakyStub 第一次 Read 失败，之后成功（skip 回退语义验证）。
type flakyStub struct {
	fallback string
	calls    int
}

func (f *flakyStub) Spec() tool.Spec {
	return tool.Spec{Name: "f.q", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: f.fallback}}
}
func (f *flakyStub) Read(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	f.calls++
	if f.calls == 1 {
		return nil, errors.New("transient boom")
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// preflightStub 实现 tool.Reader + tool.Preflighter（主机探针语义的最小桩）。
type preflightStub struct {
	spec   tool.Spec
	err    error
	checks int
	reads  int
}

func (p *preflightStub) Spec() tool.Spec { return p.spec }
func (p *preflightStub) Check(_ context.Context) error {
	p.checks++
	return p.err
}
func (p *preflightStub) Read(_ context.Context, _ tool.Query) (json.RawMessage, error) {
	p.reads++
	return json.RawMessage(`{"ok":true}`), nil
}

// 架构不变量（spec 2026-12-25 §4/§8 运行期负测）：预检失败 → gate_deny 审计
// + reject 账本行，Read 永不执行（零 Observation）。
func TestSessionPreflightDenyAudited(t *testing.T) {
	dir := t.TempDir()
	pf := &preflightStub{
		spec: tool.Spec{Name: "host.p", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}},
		err:  errors.New("platform mismatch"),
	}
	reg := newReg(t, pf)
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "host.p", Query: tool.Query{Kind: "host", Target: "cpu"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock()).
		WithAudit(&store.JSONLStore{Dir: dir}, "run-pf")
	res, err := s.Run(context.Background())
	if err == nil || !contains(err.Error(), "预检拒绝") {
		t.Fatalf("预检失败必须拒绝会话: %v", err)
	}
	if pf.reads != 0 {
		t.Fatalf("预检失败后 Read 不得执行（实读 %d 次）", pf.reads)
	}
	if pf.checks != 1 {
		t.Fatalf("Check 必须恰好一次（实得 %d）", pf.checks)
	}
	entries := res.Ledger.Entries()
	if len(entries) != 1 || entries[0].Kind != "reject" {
		t.Fatalf("账本应只有一行 reject，实得 %+v", entries)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "run-pf.events.jsonl"))
	if !contains(string(data), `"gate_deny"`) {
		t.Fatal("审计流必须含 gate_deny 事件")
	}
}

// 预检结果全会话缓存：两次 observe 只 Check 一次（spec §4 缓存语义）。
func TestSessionPreflightCached(t *testing.T) {
	pf := &preflightStub{spec: tool.Spec{Name: "host.p", Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}}}
	reg := newReg(t, pf)
	diag, _ := evidence.NewDiagnosis("结论", []evidence.Ref{{ObsID: "obs_0001", Claim: "探针观察"}}, nil)
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "host.p", Query: tool.Query{Kind: "host", Target: "cpu"}},
		ObserveAction{Tool: "host.p", Query: tool.Query{Kind: "host", Target: "memory"}},
		ConcludeAction{Diag: diag},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock())
	res, err := s.Run(context.Background())
	if err != nil || res.Diagnosis == nil {
		t.Fatalf("预检通过应跑至结论: %v", err)
	}
	if pf.checks != 1 {
		t.Fatalf("两次 observe 只应预检一次（实得 %d）", pf.checks)
	}
	if pf.reads != 2 {
		t.Fatalf("应读取两次（实得 %d）", pf.reads)
	}
}

// 墙钟预算：注入时钟推进超限 → 诚实 nil 诊断。
func TestSessionWallClockBudget(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC)
	calls := 0
	advancing := func() time.Time {
		calls++
		return base.Add(time.Duration(calls) * time.Minute) // 每次查询时钟 +1min
	}
	reg := newReg(t, stubReader{})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p,
		Budget{MaxSteps: 10, MaxWall: 90 * time.Second}, advancing)
	res, err := s.Run(context.Background())
	if !errors.Is(err, ErrBudgetExhausted) || res.Diagnosis != nil {
		t.Fatalf("墙钟超限必须诚实失败: err=%v", err)
	}
}

// planner 显式错误 → ErrPlannerFailed（如 Runbook 步尽未 conclude）。
func TestSessionPlannerError(t *testing.T) {
	reg := newReg(t, stubReader{})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock())
	if _, err := s.Run(context.Background()); !errors.Is(err, ErrPlannerFailed) {
		t.Fatalf("期望 ErrPlannerFailed，实得 %v", err)
	}
}

// 密封 Action 破坏防线：包内伪造第四种 Action（包外无法实现 isAction）也应被拒。
type rogueAction struct{}

func (rogueAction) isAction() {}

func TestSessionRejectsUnknownAction(t *testing.T) {
	reg := newReg(t, stubReader{})
	p := &scriptedPlanner{actions: []Action{rogueAction{}}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5}, clock())
	res, err := s.Run(context.Background())
	if err == nil || !contains(err.Error(), "密封被破坏") {
		t.Fatalf("未知 Action 必须被拒: %v", err)
	}
	if res.Diagnosis != nil {
		t.Fatal("未知 Action 不得产出诊断")
	}
}

// skip 回退在 MaxToolErrors 容忍期内继续；超额即失败。
func TestSessionToolErrorBudget(t *testing.T) {
	reg := newReg(t, errStub{fallback: "skip"})
	p := &scriptedPlanner{actions: []Action{
		ObserveAction{Tool: "e.q", Query: tool.Query{Kind: "metric", Target: "m"}},
		ObserveAction{Tool: "e.q", Query: tool.Query{Kind: "metric", Target: "m"}},
	}}
	s := NewSession(inc(), reg, tool.NewGate(tool.AutonomyInvestigate), p, Budget{MaxSteps: 5, MaxToolErrors: 1}, clock())
	if _, err := s.Run(context.Background()); !contains(err.Error(), "tool e.q 失败") {
		t.Fatalf("超额工具错误必须失败: %v", err)
	}
}

func TestInvalidConclude(t *testing.T) {
	for _, d := range []*evidence.Diagnosis{nil, {}} {
		s := NewSession(inc(), newReg(t, stubReader{}), tool.NewGate(tool.AutonomyInvestigate), &scriptedPlanner{actions: []Action{ConcludeAction{Diag: d}}}, Budget{MaxSteps: 2}, clock())
		res, err := s.Run(t.Context())
		if err == nil || res.Diagnosis != nil || len(res.Ledger.Entries()) != 1 || res.Ledger.Entries()[0].Kind != "reject" {
			t.Fatal("invalid diagnosis escaped", res)
		}
	}
}

func TestAuditWriteFailure(t *testing.T) {
	block := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(block, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := evidence.NewDiagnosis("x", []evidence.Ref{{ObsID: "obs_0001", Claim: "ok"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, actions := range [][]Action{
		{ObserveAction{Tool: "t.q", Query: tool.Query{Kind: "metric"}}, ConcludeAction{Diag: d}},
		{RequestMaterialAction{Need: "more"}},
		{ObserveAction{Tool: "unknown"}},
	} {
		s := NewSession(inc(), newReg(t, stubReader{}), tool.NewGate(tool.AutonomyInvestigate), &scriptedPlanner{actions: actions}, Budget{MaxSteps: 4}, clock()).WithAudit(&store.JSONLStore{Dir: block}, "x")
		res, err := s.Run(t.Context())
		var pathErr *os.PathError
		if !errors.Is(err, ErrAuditWrite) || !errors.As(err, &pathErr) || res.Err == nil || res.Diagnosis != nil {
			t.Fatalf("lost audit error: %v", err)
		}
		for _, e := range res.Ledger.Entries() {
			if e.Kind == "conclude" {
				t.Fatal("concluded despite failed audit")
			}
		}
	}
}
