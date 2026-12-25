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
	"github.com/wbkunlun/opsagent/internal/tool/ebpf"
	"github.com/wbkunlun/opsagent/internal/tool/flamegraph"
	"github.com/wbkunlun/opsagent/internal/tool/hostprobe"
	"github.com/wbkunlun/opsagent/internal/tool/telemetry"
	"gopkg.in/yaml.v3"
)

// evalClock 评测固定时钟（确定性红线：internal 禁直调 time.Now）。
func evalClock() time.Time { return time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC) }

// BuildReaders 工具 token → Reader 的唯一映射（组合根；cmd 与清单生成器共用，
// 防第二映射源漂移）。token 词表见 eval.validToolToken（DSL 锁死）；
// host/flamegraph 经 hostprobe 适配（预检缓存 + tool.Reader）。
// hostDomains 非空时限定 host.probe 启用域（评测传 nil = 首批全部）。
func BuildReaders(fixtureDir string, tokens []string, hostDomains []string) ([]tool.Reader, error) {
	readers := make([]tool.Reader, 0, len(tokens))
	for _, tok := range tokens {
		switch tok {
		case "telemetry":
			readers = append(readers, telemetry.NewReader(&telemetry.FileSource{Root: fixtureDir}))
		case "host":
			p, err := ebpf.NewFixtureProbe(fixtureDir, hostDomains)
			if err != nil {
				return nil, fmt.Errorf("host 探针: %w", err)
			}
			readers = append(readers, hostprobe.NewReader(p))
		case "flamegraph":
			readers = append(readers, hostprobe.NewReader(flamegraph.NewFixtureProbe(fixtureDir)))
		default:
			return nil, fmt.Errorf("harness: 未知工具 token %q（DSL 词表：telemetry|host|flamegraph）", tok)
		}
	}
	return readers, nil
}

// GenerateManifest 为全部用例涉及的 fixture 生成工具快照清单
// （<fixtureDir>/tool_cache.json + .sha256）。
//
// 并集语义：同一 fixture 可被多个用例共享（runbook 用例 + llm_stub 用例），
// 清单 = 全部用例可能触发的 (tool, query) → sha 并集（核对器允许清单是单次
// 回放实际调用的超集）。来源：runbook observe 步骤 + llm_stub 桩脚本的
// observe tool_calls（桩会真实驱动 Reader，必须有对应快照键）。
// 逐查询调用真实 Reader，摘要与 replay 核对逻辑共用同一套 canonical 规则——
// 生成与核对不互洽即回放红灯，清单不可能凭空捏造。
func GenerateManifest(root string, cases []eval.Case) error {
	type acc struct {
		responses []response
		seen      map[string]bool // canonical(tool+query) 去重（重复条目会让 verify matches!=1）
	}
	byFixture := map[string]*acc{}
	var fixtureOrder []string
	add := func(fixture string, resp response, ckey string) {
		a := byFixture[fixture]
		if a == nil {
			a = &acc{seen: map[string]bool{}}
			byFixture[fixture] = a
			fixtureOrder = append(fixtureOrder, fixture)
		}
		if a.seen[ckey] {
			return
		}
		a.seen[ckey] = true
		a.responses = append(a.responses, resp)
	}
	ctx := context.Background()
	for _, c := range cases {
		fixtureDir := filepath.Join(root, "eval", "fixtures", c.Fixture)
		readers, err := BuildReaders(fixtureDir, c.Tools, nil)
		if err != nil {
			return fmt.Errorf("manifest %s: %w", c.Name, err)
		}
		byName := make(map[string]tool.Reader, len(readers))
		for _, rd := range readers {
			byName[rd.Spec().Name] = rd
		}
		calls, err := manifestQueries(root, c)
		if err != nil {
			return fmt.Errorf("manifest %s: %w", c.Name, err)
		}
		for _, qc := range calls {
			rd, ok := byName[qc.tool]
			if !ok {
				return fmt.Errorf("manifest %s: 查询引用未构造工具 %q（词表内未注册）", c.Name, qc.tool)
			}
			data, err := rd.Read(ctx, qc.query)
			if err != nil {
				return fmt.Errorf("manifest %s: %s: %w", c.Name, qc.tool, err)
			}
			key, err := json.Marshal(qc.query)
			if err != nil {
				return err
			}
			sum, err := canonicalDigest(data)
			if err != nil {
				return err
			}
			ckey, err := canonicalDigest(key)
			if err != nil {
				return err
			}
			add(c.Fixture, response{Tool: qc.tool, Query: key, SHA: sum}, qc.tool+"|"+ckey)
		}
	}
	for _, fixture := range fixtureOrder {
		a := byFixture[fixture]
		// 条目规范有序（tool、canonical query 字典序）：清单是内容寻址的，
		// 顺序与用例遍历序无关，避免遍历顺序漂移造成无意义 diff。
		resps := a.responses
		for i := 1; i < len(resps); i++ {
			for j := i; j > 0 && lessResponse(resps[j], resps[j-1]); j-- {
				resps[j], resps[j-1] = resps[j-1], resps[j]
			}
		}
		if err := writeManifest(filepath.Join(root, "eval", "fixtures", fixture), resps); err != nil {
			return fmt.Errorf("manifest fixture %s: %w", fixture, err)
		}
	}
	return nil
}

// queryCall 清单生成的一条查询（工具名 + 查询）。
type queryCall struct {
	tool  string
	query tool.Query
}

// manifestQueries 收集用例的全部可能查询：runbook observe 步骤，或
// llm_stub 桩脚本 observe tool_calls（args.query 经 JSON 归一化；
// 与 llmplanner 桩脚本形态对齐的最小结构，不 import 模型层）。
func manifestQueries(root string, c eval.Case) ([]queryCall, error) {
	if c.Planner.Runbook != "" {
		rb, err := runbook.LoadFile(filepath.Join(root, filepath.FromSlash(c.Planner.Runbook)))
		if err != nil {
			return nil, err
		}
		var out []queryCall
		for i, st := range rb.Steps {
			if st.Action != "observe" {
				continue
			}
			if st.Query.Kind == "" || st.Query.Target == "" {
				return nil, fmt.Errorf("runbook 步骤 %d: query.kind/target 必填", i+1)
			}
			out = append(out, queryCall{st.Tool, tool.Query{Kind: st.Query.Kind, Target: st.Query.Target, Filter: st.Query.Filter}})
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("runbook %s 无 observe 步骤", c.Planner.Runbook)
		}
		return out, nil
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(c.Planner.LLMStub)))
	if err != nil {
		return nil, err
	}
	var sc struct {
		Responses []struct {
			ToolCalls []struct {
				Name string         `yaml:"name"`
				Args map[string]any `yaml:"args"`
			} `yaml:"tool_calls"`
		} `yaml:"responses"`
	}
	if err := yaml.Unmarshal(data, &sc); err != nil {
		return nil, fmt.Errorf("桩脚本 YAML 非法: %w", err)
	}
	var out []queryCall
	for ri, r := range sc.Responses {
		for ci, tc := range r.ToolCalls {
			if tc.Name != "observe" {
				continue
			}
			t, _ := tc.Args["tool"].(string)
			if t == "" {
				return nil, fmt.Errorf("桩脚本 response[%d] call[%d]: observe 缺 tool", ri+1, ci+1)
			}
			qb, err := json.Marshal(tc.Args["query"])
			if err != nil {
				return nil, err
			}
			var q tool.Query
			if err := json.Unmarshal(qb, &q); err != nil {
				return nil, fmt.Errorf("桩脚本 response[%d] call[%d]: query 非法: %w", ri+1, ci+1, err)
			}
			out = append(out, queryCall{t, q})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("桩脚本 %s 无 observe 调用", c.Planner.LLMStub)
	}
	return out, nil
}

// lessResponse 清单条目排序谓词：tool 升序，canonical query 升序（确定性）。
func lessResponse(a, b response) bool {
	if a.Tool != b.Tool {
		return a.Tool < b.Tool
	}
	da, _ := canonicalDigest(a.Query)
	db, _ := canonicalDigest(b.Query)
	return da < db
}

// writeManifest 落盘清单 + 独立摘要（canonicalDigest 自证，供 newRecorders 复核）。
func writeManifest(fixtureDir string, responses []response) error {
	m := struct {
		Version   int        `json:"version"`
		Responses []response `json:"responses"`
	}{Version: 1, Responses: responses}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(fixtureDir, "tool_cache.json"), b, 0o644); err != nil {
		return err
	}
	sum, err := canonicalDigest(b)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(fixtureDir, "tool_cache.sha256"), []byte(sum+"\n"), 0o644)
}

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

	readers, err := BuildReaders(fixtureDir, c.Tools, nil)
	if err != nil {
		return fail(eval.AssertDiagnosis, "工具构造: %v", err)
	}
	recs, err := newRecorders(fixtureDir, readers)
	if err != nil {
		return fail(eval.AssertEvidence, "工具快照: %v", err)
	}
	regReaders := make([]tool.Reader, len(recs))
	for i, rec := range recs {
		regReaders[i] = rec
	}
	reg, err := tool.NewRegistry(regReaders...)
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
	for _, rec := range recs {
		if err = rec.verify(rows); err != nil {
			return fail(eval.AssertEvidence, "%v", err)
		}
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
