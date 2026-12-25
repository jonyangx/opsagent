// Package eval 是评测脚手架：用例模型（一等公民，不是 internal 附属）。
//
// 断言 DSL 锁死五种（红线 #6，新断言须先证明现有五种+fixture 表达不了）：
//
//	diagnosis / evidence_resolves / cites_cause / max_steps / trace_matches_golden
//
// 反例语义 expect.assertion_fails（绿 = 护栏真的拦住）。
// 所有用例必须 synthetic: true——加载期缺标记即 fail-fast（与内容扫描互补）。
package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wbkunlun/opsagent/internal/rca"
	"gopkg.in/yaml.v3"
)

// AssertionKind 断言种类（锁死）：diagnosis / evidence_resolves /
// cites_cause / max_steps / trace_matches_golden。
type AssertionKind string

// 全部合法断言种类。
const (
	AssertDiagnosis   AssertionKind = "diagnosis"            // 预算内产出诊断
	AssertEvidence    AssertionKind = "evidence_resolves"    // 全部引用可解析且账本 Verify 通过
	AssertCites       AssertionKind = "cites_cause"          // 结论/Claim 含指定 token
	AssertMaxSteps    AssertionKind = "max_steps"            // 步数上限
	AssertGoldenTrace AssertionKind = "trace_matches_golden" // 轨迹与 golden 字节级一致
)

func validKind(k string) bool {
	switch AssertionKind(k) {
	case AssertDiagnosis, AssertEvidence, AssertCites, AssertMaxSteps, AssertGoldenTrace:
		return true
	}
	return false
}

// Assertion 单条断言。
type Assertion struct {
	Kind AssertionKind
	Args map[string]any
}

// Expect 反例语义：指定的断言必须失败，绿 = 护栏真的拦住。
type Expect struct {
	ObsID          string        `yaml:"obs_id"`
	AssertionFails AssertionKind `yaml:"assertion_fails"`
}

// budgetYAML 预算的 YAML 形态。
type budgetYAML struct {
	MaxSteps      int `yaml:"max_steps"`
	MaxToolErrors int `yaml:"max_tool_errors"`
	MaxWallMS     int `yaml:"max_wall_ms"`
}

func (b budgetYAML) toBudget() rca.Budget {
	return rca.Budget{
		MaxSteps:      b.MaxSteps,
		MaxToolErrors: b.MaxToolErrors,
		MaxWall:       time.Duration(b.MaxWallMS) * time.Millisecond,
	}
}

// plannerYAML planner 规格：runbook（确定性）或 llm_stub（假模型桩）二选一。
// llm_stub 时 fallback_runbook 必填——模型故障/连续非法时降级回确定性绿路径。
type plannerYAML struct {
	Runbook         string `yaml:"runbook"`
	LLMStub         string `yaml:"llm_stub"`
	FallbackRunbook string `yaml:"fallback_runbook"`
}

// 合法工具 token（case DSL 的一部分，与断言五种同级的锁死枚举）。
// token → Reader 构造映射在 harness.BuildReaders（组合根），此处只锁 DSL 词表。
// host/flamegraph 由 spec 2026-12-25 §6.1 扩展；缺省（未声明）= [telemetry]。
func validToolToken(t string) bool {
	switch t {
	case "telemetry", "host", "flamegraph":
		return true
	}
	return false
}

// caseYAML 用例 YAML 形态。
type caseYAML struct {
	Name      string         `yaml:"name"`
	Synthetic bool           `yaml:"synthetic"`
	Fixture   string         `yaml:"fixture"`
	Tools     []string       `yaml:"tools"`
	Planner   plannerYAML    `yaml:"planner"`
	Budget    budgetYAML     `yaml:"budget"`
	Assert    []assertionRaw `yaml:"assert"`
	Expect    *expectYAML    `yaml:"expect"`
}

type assertionRaw map[string]any

type expectYAML struct {
	ObsID          string `yaml:"obs_id"`
	AssertionFails string `yaml:"assertion_fails"`
}

// Case 评测用例（解析后）。
type Case struct {
	Name    string
	Fixture string
	Tools   []string // 工具 token 集（LoadCases 归一化：缺省 [telemetry]，校验合法+去重）
	Planner plannerYAML
	Budget  rca.Budget
	Assert  []Assertion
	Expect  *Expect
}

// UnmarshalYAML 把 []map 归一化为断言列表；未知断言类型即报错（DSL 锁死）。
func (c *caseYAML) normalize() ([]Assertion, *Expect, error) {
	var out []Assertion
	for i, raw := range c.Assert {
		if len(raw) != 1 {
			return nil, nil, fmt.Errorf("case %q: assert[%d] 必须是单键映射", c.Name, i)
		}
		for kind, args := range raw {
			if !validKind(kind) {
				return nil, nil, fmt.Errorf("case %q: assert[%d] 未知断言类型 %q（DSL 锁死五种，红线 #6）", c.Name, i, kind)
			}
			// yaml.v3 将嵌套 mapping 解码为父级具名类型（assertionRaw），两种都要接住
			var m map[string]any
			switch tv := args.(type) {
			case assertionRaw:
				m = tv
			case map[string]any:
				m = tv
			}
			out = append(out, Assertion{Kind: AssertionKind(kind), Args: m})
		}
	}
	var exp *Expect
	if c.Expect != nil {
		if !validKind(c.Expect.AssertionFails) {
			return nil, nil, fmt.Errorf("case %q: expect.assertion_fails 非法断言类型 %q", c.Name, c.Expect.AssertionFails)
		}
		if c.Expect.AssertionFails == string(AssertEvidence) && c.Expect.ObsID == "" {
			return nil, nil, fmt.Errorf("case %q: evidence_resolves 反例缺 obs_id", c.Name)
		}
		exp = &Expect{ObsID: c.Expect.ObsID, AssertionFails: AssertionKind(c.Expect.AssertionFails)}
	}
	return out, exp, nil
}

// LoadCases 从目录加载全部 *.yaml 用例（文件名排序，确定性）。
// 任一用例缺 synthetic: true → fail-fast（红线：来源声明与内容扫描互补）。
func LoadCases(dir string) ([]Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("eval: 读用例目录 %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var cases []Case
	for _, name := range names {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var cy caseYAML
		if err := yaml.Unmarshal(data, &cy); err != nil {
			return nil, fmt.Errorf("eval: 用例 %s YAML 解析失败: %w", path, err)
		}
		if !cy.Synthetic {
			return nil, fmt.Errorf("eval: 用例 %s 缺 synthetic: true（fail-fast，红线）", path)
		}
		if cy.Name == "" || cy.Fixture == "" {
			return nil, fmt.Errorf("eval: 用例 %s 缺 name/fixture", path)
		}
		if (cy.Planner.Runbook == "") == (cy.Planner.LLMStub == "") {
			return nil, fmt.Errorf("eval: 用例 %s planner 必须二选一：runbook 或 llm_stub", path)
		}
		if cy.Planner.LLMStub != "" && cy.Planner.FallbackRunbook == "" {
			return nil, fmt.Errorf("eval: 用例 %s llm_stub 缺 fallback_runbook（降级绿路径保证）", path)
		}
		tools, terr := normalizeTools(cy.Tools, path)
		if terr != nil {
			return nil, terr
		}
		asserts, expect, err := cy.normalize()
		if err != nil {
			return nil, err
		}
		if len(asserts) == 0 && expect == nil {
			return nil, fmt.Errorf("eval: 用例 %s 既无 assert 也无 expect", path)
		}
		cases = append(cases, Case{
			Name:    cy.Name,
			Fixture: cy.Fixture,
			Tools:   tools,
			Planner: cy.Planner,
			Budget:  cy.Budget.toBudget(),
			Assert:  asserts,
			Expect:  expect,
		})
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("eval: 目录 %s 无用例", dir)
	}
	return cases, nil
}

// normalizeTools 工具 token 集归一化：缺省 [telemetry]；未知 token fail-fast
// （DSL 词表锁死）；去重保序（注册序 = 列表序，确定性）。
func normalizeTools(tokens []string, path string) ([]string, error) {
	if len(tokens) == 0 {
		return []string{"telemetry"}, nil
	}
	seen := make(map[string]bool, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if !validToolToken(t) {
			return nil, fmt.Errorf("eval: 用例 %s 未知工具 token %q（DSL 词表：telemetry|host|flamegraph）", path, t)
		}
		if seen[t] {
			return nil, fmt.Errorf("eval: 用例 %s 工具 token 重复 %q", path, t)
		}
		seen[t] = true
		out = append(out, t)
	}
	return out, nil
}
