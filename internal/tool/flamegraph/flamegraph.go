// Package flamegraph 是火焰图分析工具 flamegraph.analyze（spec 2026-12-25 §6）。
//
// 职责：折叠栈（folded stacks）与 Go pprof profile → 聚合 → 结构化火焰图 JSON。
// 结构化数据是 profile kind 的 Observation，进证据账本、可被诊断引用
// （「top1 栈占 CPU 62%」正是 RCA 证据）；SVG/HTML 渲染物不入账本——
// 渲染是展示层职责，本包不产视觉物。
//
// 确定性（spec §8：火焰图可全绿进公开 CI）：
//   - 聚合是纯数据操作（排序+累加）：children 按 frame 字典序、top 按
//     count 降序 + stack 字典序并列；
//   - 输出不含时间戳（采集时间属采集层，不进分析结果）；
//   - 注入时钟下两次运行字节级一致 → golden 可回放。
//
// 输入格式：folded（Brendan Gregg 折叠栈文本，评测首选）与 pprof（gzip 压缩的
// profile.proto，最小子集解码器，纯 stdlib）。协程（goroutine）剖析经 pprof
// 快照供给——eBPF 无协程维度（spec §1 澄清），两个工具由此互补成链。
//
// 边界：本包是分析器，不做采集；fixture 供给见 FixtureProbe，真实剖析采集
// 是后续受控验证单的事。
package flamegraph

import "encoding/json"

// Sample 单条栈样本（frames 根→叶序）。
type Sample struct {
	Frames []string
	Count  int64
}

// Node 火焰图树节点。
type Node struct {
	Frame    string  `json:"frame"`
	Total    int64   `json:"total"`              // 累计样本数（自身+子孙）
	Self     int64   `json:"self"`               // 叶子样本数（栈在此帧终止）
	Children []*Node `json:"children,omitempty"` // 按 Frame 字典序（确定性）
}

// TopEntry top-K 热点栈（按完整栈聚合）。
type TopEntry struct {
	Stack string `json:"stack"` // 根→叶 ";".join
	Count int64  `json:"count"`
}

// Profile 结构化火焰图（canonical JSON，进证据账本）。
type Profile struct {
	Source string     `json:"source"` // folded | pprof
	Units  string     `json:"units"`  // 如 "count"、"samples/count"
	Total  int64      `json:"total"`  // 样本总数
	Roots  []*Node    `json:"roots"`  // 按 Frame 字典序
	Top    []TopEntry `json:"top"`    // 按 Count 降序、Stack 字典序并列，截断 topK
}

// topK 热点栈截断数（最小化：不参数化，评测量级足够）。
const topK = 5

// MarshalJSON 透传（显式声明以确保 canonical 序列化通道唯一）。
func (p *Profile) MarshalJSON() ([]byte, error) {
	type alias Profile
	return json.Marshal((*alias)(p))
}

// Aggregate 聚合样本为结构化火焰图。source/units 由调用方按输入格式给定。
// 全程确定性：树 children 与 roots 按 frame 字典序，top 按 count 降序、
// stack 字典序并列。
func Aggregate(source, units string, samples []Sample) (*Profile, error) {
	p := &Profile{Source: source, Units: units}
	byStack := make(map[string]int64, len(samples)) // 完整栈 → 计数（top 用）
	for _, s := range samples {
		if len(s.Frames) == 0 {
			return nil, errShort("样本缺栈帧")
		}
		if s.Count <= 0 {
			return nil, errShort("样本计数必须为正")
		}
		p.Total += s.Count
		// 自根向叶构树
		cur := &p.Roots
		for depth, frame := range s.Frames {
			node := findChild(*cur, frame)
			if node == nil {
				node = &Node{Frame: frame}
				*cur = append(*cur, node)
			}
			node.Total += s.Count
			if depth == len(s.Frames)-1 {
				node.Self += s.Count
			}
			cur = &node.Children
		}
		key := joinStack(s.Frames)
		byStack[key] += s.Count
	}
	if len(samples) == 0 {
		return nil, errShort("空样本输入")
	}
	sortNodes(p.Roots)
	p.Top = topEntries(byStack)
	return p, nil
}

// findChild 在同级子节点中按 frame 查找（子节点数小，线性即够且省 map 内存）。
func findChild(nodes []*Node, frame string) *Node {
	for _, n := range nodes {
		if n.Frame == frame {
			return n
		}
	}
	return nil
}

// sortNodes 递归按 Frame 字典序排序（确定性输出）。
func sortNodes(nodes []*Node) {
	for i := 1; i < len(nodes); i++ {
		for j := i; j > 0 && nodes[j].Frame < nodes[j-1].Frame; j-- {
			nodes[j], nodes[j-1] = nodes[j-1], nodes[j]
		}
	}
	for _, n := range nodes {
		sortNodes(n.Children)
	}
}

// topEntries 完整栈聚合 → top-K（count 降序、stack 字典序并列；全确定性）。
func topEntries(byStack map[string]int64) []TopEntry {
	entries := make([]TopEntry, 0, len(byStack))
	for stack, count := range byStack {
		entries = append(entries, TopEntry{Stack: stack, Count: count})
	}
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && lessTop(entries[j], entries[j-1]); j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
	if len(entries) > topK {
		entries = entries[:topK]
	}
	return entries
}

// lessTop 排序谓词：count 降序，并列时 stack 字典序升序。
func lessTop(a, b TopEntry) bool {
	if a.Count != b.Count {
		return a.Count > b.Count
	}
	return a.Stack < b.Stack
}

func joinStack(frames []string) string {
	out := ""
	for i, f := range frames {
		if i > 0 {
			out += ";"
		}
		out += f
	}
	return out
}
