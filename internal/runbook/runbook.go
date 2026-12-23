// Package runbook 把排障 SOP 变成可执行的确定性 Planner（知识=数据）。
//
// Runbook YAML 是数据不是文档：可静态校验（Parse 期 dry-bind + Validate 期
// 工具存在性）、可执行（AsPlanner）、可评测（变更必须随附 eval/cases 用例）。
// 模板语法锁死最小集：仅支持 {{obs.N.id}}（N 为正整数）；字面 obs_NNNN 仅限
// selftest 反例使用（引擎 Resolve 会拒绝）。
package runbook

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/tool"
	"gopkg.in/yaml.v3"
)

// invalidRefMark 渲染越界引用的标记（dry-bind 侦测用）。
const invalidRefMark = "\x00invalid-ref\x00"

// Step 单步：observe（tool+query+claim）或 conclude（conclusion+refs）。
type Step struct {
	Action        string    `yaml:"action" json:"action"` // observe|conclude
	Tool          string    `yaml:"tool" json:"tool,omitempty"`
	Query         queryYAML `yaml:"query" json:"query,omitempty"`
	Claim         string    `yaml:"claim" json:"claim,omitempty"`                   // observe：该步证据支持的论断
	Conclusion    string    `yaml:"conclusion" json:"conclusion,omitempty"`         // conclude：结论
	Refs          []string  `yaml:"refs" json:"refs,omitempty"`                     // conclude：{{obs.N.id}} 或字面 obs_NNNN
	Gaps          []string  `yaml:"gaps" json:"gaps,omitempty"`                     // conclude：诚实边界
	FallbackClaim string    `yaml:"fallback_claim" json:"fallback_claim,omitempty"` // conclude：字面引用时的 Claim 兜底
}

// queryYAML 查询的 YAML 形态。
type queryYAML struct {
	Kind   string            `yaml:"kind"`
	Target string            `yaml:"target"`
	Filter map[string]string `yaml:"filter"`
}

// Runbook 可执行 SOP。
type Runbook struct {
	ID      string `yaml:"id"`
	Service string `yaml:"service"`
	Trigger string `yaml:"trigger"` // 症状描述（给人检索，机器不依赖）
	Steps   []Step `yaml:"steps"`
}

var refPattern = regexp.MustCompile(`^\{\{obs\.([0-9]+)\.id\}\}$`)
var literalPattern = regexp.MustCompile(`^obs_[0-9]{4,}$`)
var inlinePattern = regexp.MustCompile(`\{\{obs\.([0-9]+)\.id\}\}`)

// obsID 序号 k → 确定性观察 ID（与 evidence.Ledger 编号规则一致）。
func obsID(k int) string { return fmt.Sprintf("obs_%04d", k) }

// parseRefIndex 解析引用 → 观察序号 k 与是否字面引用。
func parseRefIndex(s string) (k int, literal bool, err error) {
	if literalPattern.MatchString(s) {
		var n int
		if _, serr := fmt.Sscanf(s, "obs_%d", &n); serr != nil {
			return 0, true, fmt.Errorf("runbook: 非法字面引用 %q", s)
		}
		return n, true, nil
	}
	m := refPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, false, fmt.Errorf("runbook: 非法引用 %q（仅支持 {{obs.N.id}} 或字面 obs_NNNN）", s)
	}
	if _, serr := fmt.Sscanf(m[1], "%d", &k); serr != nil {
		return 0, false, fmt.Errorf("runbook: 非法模板引用 %q", s)
	}
	return k, false, nil
}

// renderRef 渲染引用并做越界检查（produced = 当前已产出的观察数）。
func renderRef(s string, produced int) (string, error) {
	k, _, err := parseRefIndex(s)
	if err != nil {
		return "", err
	}
	if k < 1 || k > produced {
		return "", fmt.Errorf("runbook: 引用 %q 越界（当前已产出 %d 个观察）", s, produced)
	}
	return obsID(k), nil
}

// renderText 渲染 Claim 内嵌 {{obs.N.id}} 模板。
func renderText(s string, produced int) (string, error) {
	return inlinePattern.ReplaceAllStringFunc(s, func(tok string) string {
		id, rerr := renderRef(tok, produced)
		if rerr != nil {
			return invalidRefMark
		}
		return id
	}), nil
}

// Parse 解析并做 dry-bind 校验：模拟步进，模板引用必须在产出后才可用（红线 #5）。
func Parse(data []byte) (*Runbook, error) {
	var rb Runbook
	if err := yaml.Unmarshal(data, &rb); err != nil {
		return nil, fmt.Errorf("runbook: YAML 解析失败: %w", err)
	}
	if rb.ID == "" {
		return nil, fmt.Errorf("runbook: id 必填")
	}
	if len(rb.Steps) == 0 {
		return nil, fmt.Errorf("runbook %q: steps 不得为空", rb.ID)
	}
	produced := 0 // dry-bind：模拟观察计数
	for i, st := range rb.Steps {
		switch st.Action {
		case "observe":
			if st.Tool == "" {
				return nil, fmt.Errorf("runbook %q step %d: observe 必须指定 tool", rb.ID, i+1)
			}
			if st.Query.Kind == "" || st.Query.Target == "" {
				return nil, fmt.Errorf("runbook %q step %d: query.kind/target 必填", rb.ID, i+1)
			}
			if st.Claim == "" {
				return nil, fmt.Errorf("runbook %q step %d: claim 必填（该步证据支持的论断）", rb.ID, i+1)
			}
			if strings.Contains(renderedText(st.Claim, produced), invalidRefMark) {
				return nil, fmt.Errorf("runbook %q step %d: claim 模板引用越界", rb.ID, i+1)
			}
			produced++
		case "conclude":
			if st.Conclusion == "" {
				return nil, fmt.Errorf("runbook %q step %d: conclusion 必填", rb.ID, i+1)
			}
			if len(st.Refs) == 0 {
				return nil, fmt.Errorf("runbook %q step %d: 无证据结论被 Parse 拒绝（refs ≥ 1）", rb.ID, i+1)
			}
			for _, r := range st.Refs {
				if _, _, rerr := parseRefIndex(r); rerr != nil {
					return nil, fmt.Errorf("runbook %q step %d: %v", rb.ID, i+1, rerr)
				}
				if _, terr := renderRef(r, produced); terr != nil && literalPattern.MatchString(r) {
					// 字面引用允许通过 Parse（selftest 反例用），引擎 Resolve 会拒绝；
					// 但模板引用必须在 dry-bind 中越界即拒。
					continue
				} else if terr != nil {
					return nil, fmt.Errorf("runbook %q step %d: %v", rb.ID, i+1, terr)
				}
			}
		default:
			return nil, fmt.Errorf("runbook %q step %d: 非法 action %q（仅 observe|conclude）", rb.ID, i+1, st.Action)
		}
	}
	return &rb, nil
}

// renderedText 渲染包装（dry-bind 用）。
func renderedText(s string, produced int) string {
	out, _ := renderText(s, produced)
	return out
}

// LoadFile 读文件并 Parse。
func LoadFile(path string) (*Runbook, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("runbook: 读 %s: %w", path, err)
	}
	return Parse(data)
}

// Validate 静态检查：所有 observe 步引用的工具必须已注册。
func (rb *Runbook) Validate(reg *tool.Registry) error {
	for i, st := range rb.Steps {
		if st.Action != "observe" {
			continue
		}
		if _, ok := reg.Get(st.Tool); !ok {
			return fmt.Errorf("runbook %q step %d: 引用未注册工具 %q", rb.ID, i+1, st.Tool)
		}
	}
	return nil
}

// AsPlanner 把 Runbook 变成确定性 Planner（可执行 SOP = 第一个 Planner）。
func AsPlanner(rb *Runbook) rca.Planner {
	return &runbookPlanner{rb: rb}
}

type runbookPlanner struct {
	rb     *Runbook
	cursor int      // 已消耗的 Runbook 步数
	claims []string // 第 n 个观察（1-based）对应的 claim
}

// Next 按 Runbook 步进产出密封 Action；步尽而未 conclude → 显式错误（诚实失败）。
func (p *runbookPlanner) Next(_ context.Context, _ *rca.Snapshot) (rca.Action, error) {
	for p.cursor < len(p.rb.Steps) {
		st := p.rb.Steps[p.cursor]
		p.cursor++
		switch st.Action {
		case "observe":
			p.claims = append(p.claims, st.Claim) // 序号 = 观察序号（1-based）
			return rca.ObserveAction{
				Tool:  st.Tool,
				Query: tool.Query{Kind: st.Query.Kind, Target: st.Query.Target, Filter: st.Query.Filter},
			}, nil
		case "conclude":
			refs := make([]evidence.Ref, 0, len(st.Refs))
			for _, r := range st.Refs {
				id, err := renderRef(r, len(p.claims))
				if err != nil {
					// 字面引用（越界）也放行：引擎 Resolve 在此拒绝（selftest 反例路径）
					if !literalPattern.MatchString(r) {
						return nil, err
					}
					id = r
				}
				claim := p.claimFor(k(r), st.FallbackClaim)
				refs = append(refs, evidence.Ref{ObsID: id, Claim: claim})
			}
			diag, derr := evidence.NewDiagnosis(st.Conclusion, refs, st.Gaps)
			if derr != nil {
				return nil, derr
			}
			return rca.ConcludeAction{Diag: diag}, nil
		default:
			return nil, fmt.Errorf("runbook %q: 非法 action %q", p.rb.ID, st.Action)
		}
	}
	return nil, fmt.Errorf("runbook %q 已步尽而未 conclude（诚实失败，不出假结论）", p.rb.ID)
}

// k 从引用串提取观察序号。
func k(ref string) int {
	n, _, err := parseRefIndex(ref)
	if err != nil {
		return 0
	}
	return n
}

// claimFor 取第 n 个观察的 claim；字面/越界引用用兜底 claim。
func (p *runbookPlanner) claimFor(n int, fallback string) string {
	if n >= 1 && n <= len(p.claims) {
		return p.claims[n-1]
	}
	return fallback
}
