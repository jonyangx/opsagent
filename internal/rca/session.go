// Package rca 是 RCA 会话引擎：步进循环、密封 Action、证据不变量。
//
// Run 循环不变量（事实优先，引擎强制而非提示词约束）：
//   - Observe → Gate.Allow（拒绝转 gate_deny 审计）→ Registry.Get
//     （未注册 = 不变量错误）→ Preflighter.Check（首次调用，结果缓存；
//     失败转 gate_deny 审计与 reject 账本行，Read 永不执行）→ Reader.Read → Ledger.Append。
//   - Conclude → 逐引用 Ledger.Resolve（幻觉引用在此被拒）→ 落 conclude 行 → 终止。
//   - RequestMaterial → 落账本行 + 审计事件，继续循环（决策自治：向人索取资料，
//     骨架期只留痕不投递）。
//   - 预算耗尽 → Diagnosis 诚实为 nil，绝不出假结论。
//
// Planner 只回答"下一步做什么"（给 Goal 不给 Process），不持任何工具句柄；
// Snapshot 无 Registry——planner 只见已入账事实与工具目录。
package rca

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
)

// 密封 Action 错误面。
var (
	ErrUnregisteredTool = errors.New("rca: 引用了未注册工具（引擎不变量）")
	ErrBudgetExhausted  = errors.New("rca: 预算耗尽（诚实失败，无诊断）")
	ErrAuditWrite       = errors.New("rca: 审计追加失败")
	ErrPlannerFailed    = errors.New("rca: planner 失败")
)

// Action 密封接口：planner 只有三种合法产出（isAction 非导出，包外无法实现）。
type Action interface{ isAction() }

// ObserveAction 观察动作。
type ObserveAction struct {
	Tool  string
	Query tool.Query
}

// ConcludeAction 结论动作：Diagnosis 必须经 evidence.NewDiagnosis 构造。
type ConcludeAction struct{ Diag *evidence.Diagnosis }

// RequestMaterialAction 资料索取动作（决策自治、执行收敛）：
// 需要什么、为什么、支撑哪条证据链。骨架期落账本与审计，不投递。
type RequestMaterialAction struct {
	Need        string   // 要什么
	Why         string   // 为什么
	EvidenceIDs []string // 将支撑的证据/观察 ID
}

func (ObserveAction) isAction()         {}
func (ConcludeAction) isAction()        {}
func (RequestMaterialAction) isAction() {}

// Budget 执行预算（由引擎强制，不靠 planner 自觉）。
type Budget struct {
	MaxSteps      int           // 最大步数
	MaxWall       time.Duration // 最大墙钟
	MaxToolErrors int           // 工具错误容忍数
}

// Snapshot planner 视角快照：已入账事实 + 工具目录，无执行权。
type Snapshot struct {
	Incident incident.Incident
	Entries  []evidence.Entry
	Tools    []tool.Spec
	Steps    int
	Budget   Budget
}

// Planner 下一步决策接口。骨架实现：runbook.AsPlanner（确定性）；
// 未来换入 LLM Planner，引擎与评测集对任何 Planner 一视同仁。
type Planner interface {
	Next(ctx context.Context, snap *Snapshot) (Action, error)
}

// Result 会话结果。预算耗尽/失败时 Diagnosis 诚实为 nil。
type Result struct {
	Diagnosis *evidence.Diagnosis
	Ledger    *evidence.Ledger
	Steps     int
	Err       error // 引擎不变量被触犯时非 nil
}

// Session RCA 会话。
type Session struct {
	inc       incident.Incident
	reg       *tool.Registry
	gate      *tool.Gate
	planner   Planner
	budget    Budget
	now       func() time.Time
	runID     string
	audit     *store.JSONLStore // 可选：执行事件审计流
	preflight map[string]error  // 工具预检结果缓存（全会话 Check 恰好一次）
}

// NewSession 构造会话。now 必须注入（确定性红线）。
func NewSession(inc incident.Incident, reg *tool.Registry, g *tool.Gate, p Planner, b Budget, now func() time.Time) *Session {
	if now == nil {
		panic("rca: now 必须注入（确定性红线）")
	}
	return &Session{inc: inc, reg: reg, gate: g, planner: p, budget: b, now: now}
}

// WithAudit 挂执行事件审计流（gate_deny / engine_error / material_request / run_end）。
func (s *Session) WithAudit(st *store.JSONLStore, runID string) *Session {
	s.audit = st
	s.runID = runID
	return s
}

func (s *Session) auditEvent(kind store.EventKind, note string) error {
	if s.audit == nil {
		return nil
	}
	if err := s.audit.AppendEvent(s.now(), store.Event{RunID: s.runID, Kind: kind, Note: note}); err != nil {
		return fmt.Errorf("%w: %w", ErrAuditWrite, err)
	}
	return nil
}

// Run 执行会话至结论或预算耗尽。
func (s *Session) Run(ctx context.Context) (*Result, error) {
	ledger := evidence.NewLedger(s.now)
	steps := 0
	toolErrs := 0
	start := s.now()
	fail := func(kind store.EventKind, cause error) (*Result, error) {
		if err := s.auditEvent(kind, cause.Error()); err != nil {
			cause = errors.Join(cause, err)
		}
		return &Result{Ledger: ledger, Steps: steps, Err: cause}, cause
	}

	for {
		if ctx.Err() != nil {
			return fail(store.EventEngineError, ctx.Err())
		}
		if steps >= s.budget.MaxSteps {
			return fail(store.EventEngineError, ErrBudgetExhausted)
		}
		if s.budget.MaxWall > 0 && s.now().Sub(start) > s.budget.MaxWall {
			return fail(store.EventEngineError, ErrBudgetExhausted)
		}

		act, err := s.planner.Next(ctx, &Snapshot{
			Incident: s.inc,
			Entries:  ledger.Entries(),
			Tools:    s.reg.Specs(),
			Steps:    steps,
			Budget:   s.budget,
		})
		if err != nil {
			return fail(store.EventEngineError, fmt.Errorf("%w: %v", ErrPlannerFailed, err))
		}

		switch a := act.(type) {
		case ObserveAction:
			steps++
			rd, ok := s.reg.Get(a.Tool)
			if !ok {
				note := fmt.Sprintf("observe %q: %v", a.Tool, ErrUnregisteredTool)
				ledger.AppendEntry("reject", nil, note)
				return fail(store.EventEngineError, fmt.Errorf("observe %q: %w", a.Tool, ErrUnregisteredTool))
			}
			if err := s.gate.Allow(rd.Spec().Perm); err != nil {
				note := fmt.Sprintf("observe %q: %v", a.Tool, err)
				ledger.AppendEntry("reject", nil, note)
				return fail(store.EventGateDeny, fmt.Errorf("rca: gate 拒绝: %w", err))
			}
			// 运行前能力预检（tool.Preflighter 可选实现，主机探针必须实现）：
			// 结果全会话缓存；失败语义等同 gate 拒绝——reject 账本行 + gate_deny 审计，
			// Read 永不执行（不支持的环境产不出数据）。
			if pf, ok := rd.(tool.Preflighter); ok {
				cerr, seen := s.preflight[a.Tool]
				if !seen {
					cerr = pf.Check(ctx)
					if s.preflight == nil {
						s.preflight = make(map[string]error, 1)
					}
					s.preflight[a.Tool] = cerr
				}
				if cerr != nil {
					note := fmt.Sprintf("observe %q: 预检失败: %v", a.Tool, cerr)
					ledger.AppendEntry("reject", nil, note)
					return fail(store.EventGateDeny, fmt.Errorf("rca: %s 预检拒绝: %w", a.Tool, cerr))
				}
			}
			q := a.Query
			if !q.ValidKind() {
				note := fmt.Sprintf("observe %q: 非法 query kind %q", a.Tool, q.Kind)
				ledger.AppendEntry("reject", nil, note)
				return fail(store.EventEngineError, fmt.Errorf("rca: %s", note))
			}
			data, terr := rd.Read(ctx, q)
			if terr != nil {
				toolErrs++
				ledger.AppendEntry("error", nil, fmt.Sprintf("observe %q: %v", a.Tool, terr))
				fb := rd.Spec().Fallback
				if fb.OnError == "abort" || toolErrs > s.budget.MaxToolErrors {
					return fail(store.EventEngineError, fmt.Errorf("rca: tool %s 失败: %w", a.Tool, terr))
				}
				continue // "skip" / 容忍期内继续
			}
			if _, aerr := ledger.Append(a.Tool, q, data); aerr != nil {
				return fail(store.EventEngineError, aerr)
			}

		case ConcludeAction:
			if err := a.Diag.Validate(); err != nil {
				ledger.AppendEntry("reject", nil, err.Error())
				return fail(store.EventEngineError, err)
			}
			for _, ref := range a.Diag.Refs() {
				if _, rerr := ledger.Resolve(ref); rerr != nil {
					ledger.AppendEntry("reject", a.Diag, rerr.Error())
					return fail(store.EventEngineError, rerr)
				}
			}
			if verr := ledger.Verify(); verr != nil {
				return fail(store.EventEngineError, verr)
			}
			if err := s.auditEvent(store.EventRunEnd, "concluded"); err != nil {
				return &Result{Ledger: ledger, Steps: steps, Err: err}, err
			}
			ledger.AppendEntry("conclude", a.Diag, "")
			return &Result{Diagnosis: a.Diag, Ledger: ledger, Steps: steps, Err: nil}, nil

		case RequestMaterialAction:
			steps++
			note := fmt.Sprintf("need=%q why=%q evidence=%v", a.Need, a.Why, a.EvidenceIDs)
			ledger.AppendEntry("material_request", nil, note)
			if err := s.auditEvent(store.EventMaterialReq, note); err != nil {
				return &Result{Ledger: ledger, Steps: steps, Err: err}, err
			}
			// 决策自治：留痕继续（骨架期不投递、不阻塞）。

		default:
			// 密封接口被包外实现（理论上不可能：isAction 非导出）
			err := fmt.Errorf("rca: 未知 Action 类型 %T（密封被破坏）", act)
			return fail(store.EventEngineError, err)
		}
	}
}
