// Package harness 是回放评测 runner：LoadCases → 跑 Session → 逐断言 → Report。
//
// 确定性三件套（注入时钟 + obs 序号 ID + 静态 fixtures）保证两次运行字节级一致，
// golden 轨迹可回放比对。评分二值：断言逐条 pass/fail → 用例 pass = 全绿
// （反例按 expect 语义）→ 套件绿 = 所有用例绿，非零退出给 CI。不搞百分比。
// harness 与 cmd 薄绑定（构造注入），预留拆独立 eval main。
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wbkunlun/opsagent/internal/eval"
	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/llmplanner"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/runbook"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
	"github.com/wbkunlun/opsagent/internal/tool/telemetry"
)

// evalClock 评测固定时钟（确定性红线：internal 禁直调 time.Now）。
func evalClock() time.Time { return time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC) }

// Options runner 选项。
type Options struct {
	Root         string // 仓库根（fixture/runbook/golden 相对基准）
	OutDir       string // 轨迹产物目录（默认 <root>/eval/out）
	UpdateGolden bool   // -update：以本次轨迹覆盖 golden（须在 PR 说明差异）
}

// AssertionResult 单断言结果。
type AssertionResult struct {
	Kind   eval.AssertionKind `json:"kind"`
	Pass   bool               `json:"pass"`
	Detail string             `json:"detail,omitempty"`
}

// Report 用例报告（验收只认这个与轨迹产物，"编译通过"不算完成）。
type Report struct {
	Case        string            `json:"case"`
	Pass        bool              `json:"pass"`
	Results     []AssertionResult `json:"results"`
	TraceFile   string            `json:"trace_file"`
	AuditFile   string            `json:"audit_file"`
	ChainDigest string            `json:"chain_digest"` // 证据链哈希摘要（跨 PR 对比）
	Steps       int               `json:"steps"`
	Err         string            `json:"err,omitempty"`
}

// Run 执行全部用例，返回报告；套件绿 ⇔ 所有用例 Pass。
func Run(ctx context.Context, cases []eval.Case, o Options) ([]Report, bool) {
	if o.OutDir == "" {
		o.OutDir = filepath.Join(o.Root, "eval", "out")
	}
	failed := func(err error) ([]Report, bool) {
		return []Report{{Case: "replay", Err: err.Error()}}, false
	}
	if len(cases) == 0 {
		return failed(fmt.Errorf("空套件"))
	}
	if err := os.MkdirAll(o.OutDir, 0o755); err != nil {
		return failed(err)
	}
	// 开始新一轮即撤下旧成功标志。输出目录只允许单个发布者。
	marker := filepath.Join(o.OutDir, "report.json")
	if info, err := os.Lstat(marker); err == nil {
		if !info.Mode().IsRegular() {
			return failed(fmt.Errorf("报告目标非普通文件: %s", marker))
		}
		if err := os.Remove(marker); err != nil {
			return failed(err)
		}
	} else if !os.IsNotExist(err) {
		return failed(err)
	}
	stage, err := os.MkdirTemp(o.OutDir, ".replay-")
	if err != nil {
		return failed(err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	var reports []Report
	seen := map[string]bool{}
	allPass := true
	for _, c := range cases {
		if !filepath.IsLocal(c.Name) || filepath.Base(c.Name) != c.Name || c.Name == "." || c.Name == "report.json" || seen[c.Name] {
			return failed(fmt.Errorf("用例名非法或重复 %q", c.Name))
		}
		seen[c.Name] = true
		rep := runCase(ctx, c, o, stage)
		reports = append(reports, rep)
		allPass = allPass && rep.Pass
	}
	if !allPass {
		for i := range reports {
			reports[i].TraceFile = ""
			reports[i].AuditFile = ""
		}
		return reports, false
	}
	if err := publish(stage, o.OutDir, reports); err != nil {
		return failed(err)
	}
	return reports, true
}

// 反例须由 Resolve 返回指定引用的类型化错误，且本次落盘末行确实拒绝该引用。
func rejected(id string, err error, rows []evidence.Entry) bool {
	var missing *evidence.MissingRefError
	if !errors.As(err, &missing) || missing.Ref.ObsID != id || len(rows) == 0 {
		return false
	}
	last := rows[len(rows)-1]
	if last.Kind != "reject" || last.Note != missing.Error() || last.Diag == nil || !slices.Contains(last.Diag.Refs(), missing.Ref) {
		return false
	}
	for _, e := range rows {
		if e.Kind == "conclude" || (e.Obs != nil && e.Obs.ID == id) {
			return false
		}
	}
	return true
}

// runCase 跑单个用例并评测断言。
func runCase(ctx context.Context, c eval.Case, o Options, stage string) Report {
	rep := Report{Case: c.Name}
	fail := func(kind eval.AssertionKind, format string, args ...any) Report {
		rep.Results = append(rep.Results, AssertionResult{Kind: kind, Pass: false, Detail: fmt.Sprintf(format, args...)})
		rep.Pass = false
		return rep
	}

	fixtureDir := filepath.Join(o.Root, "eval", "fixtures", c.Fixture)
	incData, err := os.ReadFile(filepath.Join(fixtureDir, "incident.json"))
	if err != nil {
		return fail(eval.AssertDiagnosis, "读 incident: %v", err)
	}
	var inc incident.Incident
	if err := json.Unmarshal(incData, &inc); err != nil {
		return fail(eval.AssertDiagnosis, "incident 非法: %v", err)
	}

	rec, err := newRecorder(fixtureDir, telemetry.NewReader(&telemetry.FileSource{Root: fixtureDir}))
	if err != nil {
		return fail(eval.AssertEvidence, "工具快照: %v", err)
	}
	reg, err := tool.NewRegistry(rec)
	if err != nil {
		return fail(eval.AssertDiagnosis, "registry: %v", err)
	}
	audit := &store.JSONLStore{Dir: filepath.Join(stage, c.Name)}

	// planner 二选一：llm_stub（假模型桩+降级兜底）或确定性 runbook。
	var planner rca.Planner
	if c.Planner.LLMStub != "" {
		client, err := llmplanner.NewStubClient(filepath.Join(o.Root, filepath.FromSlash(c.Planner.LLMStub)))
		if err != nil {
			return fail(eval.AssertDiagnosis, "stub 加载: %v", err)
		}
		fbrb, err := runbook.LoadFile(filepath.Join(o.Root, filepath.FromSlash(c.Planner.FallbackRunbook)))
		if err != nil {
			return fail(eval.AssertDiagnosis, "fallback runbook: %v", err)
		}
		if err := fbrb.Validate(reg); err != nil {
			return fail(eval.AssertDiagnosis, "fallback runbook validate: %v", err)
		}
		planner = llmplanner.New(client, llmplanner.Config{
			Fallback: runbook.AsPlanner(fbrb),
			Audit:    audit, RunID: c.Name, MaxInvalid: 3, Now: evalClock,
		})
	} else {
		rb, err := runbook.LoadFile(filepath.Join(o.Root, filepath.FromSlash(c.Planner.Runbook)))
		if err != nil {
			return fail(eval.AssertDiagnosis, "runbook: %v", err)
		}
		if err := rb.Validate(reg); err != nil {
			return fail(eval.AssertDiagnosis, "runbook validate: %v", err)
		}
		planner = runbook.AsPlanner(rb)
	}

	sess := rca.NewSession(inc, reg, tool.NewGate(tool.AutonomyInvestigate), planner, c.Budget, evalClock)
	sess.WithAudit(audit, c.Name)
	res, rerr := sess.Run(ctx)

	rep.Steps = res.Steps
	if rerr != nil {
		rep.Err = rerr.Error()
	}
	// errors.Join 可同时含预期的 MissingRefError 与审计失败，先排除后者。
	if errors.Is(rerr, rca.ErrAuditWrite) {
		return fail(eval.AssertEvidence, "审计写入: %v", rerr)
	}
	if err := store.Verify(audit.EventPath(c.Name)); err != nil {
		return fail(eval.AssertEvidence, "审计验链: %v", err)
	}
	rep.AuditFile = filepath.Join(o.OutDir, c.Name, filepath.Base(audit.EventPath(c.Name)))
	trace, rows, err := writeTrace(filepath.Join(stage, c.Name, "trace.jsonl"), res.Ledger)
	if err != nil {
		return fail(eval.AssertEvidence, "轨迹: %v", err)
	}
	if err = rec.verify(rows); err != nil {
		return fail(eval.AssertEvidence, "%v", err)
	}
	rep.TraceFile = filepath.Join(o.OutDir, c.Name, "trace.jsonl")
	rep.ChainDigest = digest(trace)
	if rerr != nil && c.Expect == nil {
		return fail(eval.AssertDiagnosis, "引擎异常: %v", rerr)
	}

	evaluate := func(a eval.Assertion) AssertionResult {
		ar := AssertionResult{Kind: a.Kind}
		switch a.Kind {
		case eval.AssertDiagnosis:
			ar.Pass = res != nil && res.Diagnosis != nil && rerr == nil
			if !ar.Pass {
				ar.Detail = fmt.Sprintf("诊断未产出（err=%v）", rerr)
			}
		case eval.AssertEvidence:
			if res == nil || res.Diagnosis == nil || res.Ledger == nil {
				ar.Detail = "无诊断可评"
				break
			}
			if verr := res.Ledger.Verify(); verr != nil {
				ar.Detail = verr.Error()
				break
			}
			for _, ref := range res.Diagnosis.Refs() {
				if _, rerr2 := res.Ledger.Resolve(ref); rerr2 != nil {
					ar.Detail = rerr2.Error()
					break
				}
			}
			ar.Pass = ar.Detail == ""
		case eval.AssertCites:
			tok, _ := a.Args["token"].(string)
			if tok == "" {
				ar.Detail = "缺 token 参数"
				break
			}
			if res == nil || res.Diagnosis == nil {
				ar.Detail = "无诊断"
				break
			}
			hay := res.Diagnosis.Conclusion()
			for _, ref := range res.Diagnosis.Refs() {
				hay += " " + ref.Claim
			}
			ar.Pass = strings.Contains(hay, tok)
			if !ar.Pass {
				ar.Detail = fmt.Sprintf("结论与 Claim 未包含 %q", tok)
			}
		case eval.AssertMaxSteps:
			atMost, ok := a.Args["at_most"].(int)
			if !ok {
				// yaml.v3 可能给 int64/float64
				if f, isF := a.Args["at_most"].(float64); isF {
					atMost = int(f)
					ok = true
				}
			}
			if !ok {
				ar.Detail = "缺 at_most 参数"
				break
			}
			ar.Pass = res != nil && res.Steps <= atMost
			if !ar.Pass {
				ar.Detail = fmt.Sprintf("步数 %d > %d", rep.Steps, atMost)
			}
		case eval.AssertGoldenTrace:
			gp, _ := a.Args["golden"].(string)
			if gp == "" {
				ar.Detail = "缺 golden 参数"
				break
			}
			goldenPath := filepath.Join(o.Root, filepath.FromSlash(gp))
			if o.UpdateGolden {
				if werr := os.WriteFile(goldenPath, trace, 0o644); werr != nil {
					ar.Detail = werr.Error()
					break
				}
				ar.Pass = true
				ar.Detail = "golden 已更新（PR 必须说明差异原因）"
				break
			}
			want, rerr2 := os.ReadFile(goldenPath)
			if rerr2 != nil {
				ar.Detail = fmt.Sprintf("读 golden: %v（首次生成用 make replay-update）", rerr2)
				break
			}
			ar.Pass = bytes.Equal(want, trace)
			if !ar.Pass {
				ar.Detail = "轨迹与 golden 不一致（变更须在 PR 说明并 make replay-update）"
			}
		}
		return ar
	}

	for _, a := range c.Assert {
		if c.Expect != nil && c.Expect.AssertionFails == eval.AssertEvidence && a.Kind == eval.AssertEvidence {
			continue
		}
		rep.Results = append(rep.Results, evaluate(a))
	}
	if c.Expect != nil {
		exp := c.Expect
		if exp.AssertionFails != eval.AssertEvidence {
			return fail(exp.AssertionFails, "未定义该反例的拒绝依据，拒绝用任意引擎错误代替")
		}
		ok := res.Diagnosis == nil && rejected(exp.ObsID, rerr, rows)
		rep.Results = append(rep.Results, AssertionResult{Kind: exp.AssertionFails, Pass: ok, Detail: fmt.Sprintf("要求 Resolve 拒绝 %q 且轨迹以对应 reject 结束", exp.ObsID)})
	}

	// 用例绿 ⇔ 存在断言且全部通过（含 expect 反例行）
	rep.Pass = len(rep.Results) > 0
	for _, ar := range rep.Results {
		if !ar.Pass {
			rep.Pass = false
			break
		}
	}
	return rep
}

// PrintReport 人读输出（CI 日志直接可读，红灯一眼可定位）。
func PrintReport(reports []Report) string {
	var b bytes.Buffer
	for _, r := range reports {
		status := "PASS"
		if !r.Pass {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "[%s] %s steps=%d chain=%s\n", status, r.Case, r.Steps, short(r.ChainDigest))
		if r.Err != "" {
			fmt.Fprintf(&b, "      err: %s\n", r.Err)
		}
		for _, ar := range r.Results {
			mark := "  ✓"
			if !ar.Pass {
				mark = "  ✗"
			}
			fmt.Fprintf(&b, "%s %s %s\n", mark, ar.Kind, ar.Detail)
		}
		if r.TraceFile != "" {
			fmt.Fprintf(&b, "      trace: %s\n      audit: %s\n", r.TraceFile, r.AuditFile)
		}
	}
	return b.String()
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
