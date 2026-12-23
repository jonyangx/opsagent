// Package evidence 是证据账本：观察入账、哈希锚点、无证据不成诊断。
//
// 铁律（事实优先）：
//   - Diagnosis 字段全部非导出——包外直接构造结构体字面量 = 编译失败
//     （负向编译样例③），唯一正道是 NewDiagnosis 且 refs ≥ 1 且 Claim 全非空。
//   - Ledger.Resolve 解析不到的引用 = 幻觉引用，引擎在此拒绝结论。
//   - ProofHash = sha256(canonical(Tool+Query+Data))，Verify 重算全量，
//     任何篡改即报错（评测断言 evidence_resolves 与审计共用）。
//
// 确定性三件套之一：时钟注入（now func() time.Time），回放字节级一致。
package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// Observation 一次已入账的工具观察。
type Observation struct {
	ID        string          `json:"id"`         // "obs_0001"…会话内序号（确定性）
	Tool      string          `json:"tool"`       // 工具名
	Query     json.RawMessage `json:"query"`      // canonical(Query)
	At        time.Time       `json:"at"`         // 入账时间（注入时钟）
	Data      json.RawMessage `json:"data"`       // 规范化快照（canonical JSON）
	ProofHash string          `json:"proof_hash"` // sha256(canonical(Tool+Query+Data))
}

// Ref 证据引用：ObsID 必须解析到本会话账本；Claim 非空且具体。
type Ref struct {
	ObsID string `json:"obs_id"`
	Claim string `json:"claim"`
}

// Diagnosis 诊断结论：字段非导出，唯一正道是 NewDiagnosis。
type Diagnosis struct {
	conclusion string
	refs       []Ref
	gaps       []string // 诚实边界：明说没查清什么
}

// NewDiagnosis 构造诊断：refs ≥ 1 且全部 Claim 非空，否则拒绝。
func NewDiagnosis(conclusion string, refs []Ref, gaps []string) (*Diagnosis, error) {
	d := &Diagnosis{conclusion: conclusion, refs: refs, gaps: gaps}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	cp := make([]Ref, len(refs))
	copy(cp, refs)
	g := make([]string, len(gaps))
	copy(g, gaps)
	return &Diagnosis{conclusion: conclusion, refs: cp, gaps: g}, nil
}

// Validate 校验所有诊断入口，包括 nil 和绕过构造函数的零值。
func (d *Diagnosis) Validate() error {
	if d == nil || strings.TrimSpace(d.conclusion) == "" {
		return fmt.Errorf("diagnosis: conclusion 不得为空")
	}
	if len(d.refs) == 0 {
		return fmt.Errorf("diagnosis: 无证据结论被拒绝（refs ≥ 1）")
	}
	for i, r := range d.refs {
		if strings.TrimSpace(r.ObsID) == "" || strings.TrimSpace(r.Claim) == "" {
			return fmt.Errorf("diagnosis: refs[%d] 的 ObsID 与 Claim 均须非空", i)
		}
	}
	return nil
}

// Conclusion 只读访问。
func (d *Diagnosis) Conclusion() string { return d.conclusion }

// Refs 返回证据引用副本。
func (d *Diagnosis) Refs() []Ref {
	out := make([]Ref, len(d.refs))
	copy(out, d.refs)
	return out
}

// Gaps 返回未查清项副本（诚实边界）。
func (d *Diagnosis) Gaps() []string {
	out := make([]string, len(d.gaps))
	copy(out, d.gaps)
	return out
}

// diagnosisJSON 序列化形状（canonical：固定字段序）。
type diagnosisJSON struct {
	Conclusion string   `json:"conclusion"`
	Refs       []Ref    `json:"refs"`
	Gaps       []string `json:"gaps"`
}

// MarshalJSON canonical 序列化（Diagnosis 字段非导出，必须走此通道）。
func (d *Diagnosis) MarshalJSON() ([]byte, error) {
	if d == nil {
		return []byte("null"), nil
	}
	return json.Marshal(diagnosisJSON{Conclusion: d.conclusion, Refs: d.refs, Gaps: d.gaps})
}

// UnmarshalJSON 反序列化（审计重放用）。
func (d *Diagnosis) UnmarshalJSON(b []byte) error {
	var v diagnosisJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	next, err := NewDiagnosis(v.Conclusion, v.Refs, v.Gaps)
	if err != nil {
		return err
	}
	*d = *next
	return nil
}

// Entry 账本行：证据链的落盘形态（JSONL）。
type Entry struct {
	Seq  int          `json:"seq"`
	At   time.Time    `json:"at"`
	Kind string       `json:"kind"` // observe|conclude|material_request|reject|error
	Obs  *Observation `json:"obs,omitempty"`
	Diag *Diagnosis   `json:"diag,omitempty"`
	Note string       `json:"note,omitempty"`
}

// Proof 计算 sha256(canonical(Tool+Query+Data))。
func Proof(toolName string, query, data json.RawMessage) string {
	// Query/Data 必须是 canonical（map 键序固定、无空白）——encoding/json
	// 对 map 输出按键排序，struct 字段序固定，即 canonical。
	blob, err := json.Marshal(struct {
		Tool  string          `json:"tool"`
		Query json.RawMessage `json:"query"`
		Data  json.RawMessage `json:"data"`
	}{Tool: toolName, Query: query, Data: data})
	if err != nil {
		// 不可达：RawMessage 已是合法 JSON；防御性回退
		h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s", toolName, query, data)))
		return hex.EncodeToString(h[:])
	}
	h := sha256.Sum256(blob)
	return hex.EncodeToString(h[:])
}

// canonical 任意值 → canonical JSON 字节。
func canonical(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("evidence: canonical 序列化失败: %v", err))
	}
	return b
}

// Ledger 证据账本（会话内）。
type Ledger struct {
	entries []Entry
	byID    map[string]*Observation
	seq     int // 全部账本行（含 conclude/reject/error/material_request）的行号
	obsSeq  int // 观察专用计数：obs_%04d 只数观察（runbook {{obs.N.id}} 语义 = 第 N 个观察）
	now     func() time.Time
}

// NewLedger 构造账本；now 必须注入（internal 禁直调 time.Now）。
func NewLedger(now func() time.Time) *Ledger {
	if now == nil {
		panic("evidence: now 必须注入（确定性红线）")
	}
	return &Ledger{byID: make(map[string]*Observation), now: now}
}

// Append 入账一次观察：分配序号 ID、计算 ProofHash、落 observe 行。
func (l *Ledger) Append(toolName string, q tool.Query, data json.RawMessage) (*Observation, error) {
	l.seq++
	l.obsSeq++
	obs := &Observation{
		ID:        fmt.Sprintf("obs_%04d", l.obsSeq),
		Tool:      toolName,
		Query:     canonical(q),
		At:        l.now(),
		Data:      data,
		ProofHash: Proof(toolName, canonical(q), data),
	}
	l.entries = append(l.entries, Entry{Seq: l.seq, At: obs.At, Kind: "observe", Obs: obs})
	l.byID[obs.ID] = obs
	return obs, nil
}

// AppendEntry 落一条非观察行（conclude/reject/error/material_request）。
func (l *Ledger) AppendEntry(kind string, d *Diagnosis, note string) Entry {
	l.seq++
	e := Entry{Seq: l.seq, At: l.now(), Kind: kind, Diag: d, Note: note}
	l.entries = append(l.entries, e)
	return e
}

// MissingRefError 只在 Resolve 找不到本会话观察时返回。
type MissingRefError struct{ Ref Ref }

func (e *MissingRefError) Error() string {
	return fmt.Sprintf("ledger: 幻觉引用 %q 不在本会话账本（claim=%q）", e.Ref.ObsID, e.Ref.Claim)
}

// Resolve 解析引用；解析不到 = 幻觉引用，返回错误（引擎在此拒绝结论）。
func (l *Ledger) Resolve(ref Ref) (*Observation, error) {
	if ref.ObsID == "" {
		return nil, fmt.Errorf("ledger: 引用 ObsID 为空")
	}
	obs, ok := l.byID[ref.ObsID]
	if !ok {
		return nil, &MissingRefError{Ref: ref}
	}
	return obs, nil
}

// Verify 重算全量 ProofHash，篡改即报错。
func (l *Ledger) Verify() error {
	for _, e := range l.entries {
		if e.Obs == nil {
			continue
		}
		want := Proof(e.Obs.Tool, e.Obs.Query, e.Obs.Data)
		if want != e.Obs.ProofHash {
			return fmt.Errorf("ledger: 观察 %s 证据被篡改（proof mismatch）", e.Obs.ID)
		}
	}
	return nil
}

// Entries 返回账本行副本（planner 只读快照用）。
func (l *Ledger) Entries() []Entry {
	out := make([]Entry, len(l.entries))
	copy(out, l.entries)
	return out
}

// WriteJSONL 将账本写成 JSONL（golden 轨迹与审计落盘共用序列化）。
func (l *Ledger) WriteJSONL(w io.Writer) error {
	for _, e := range l.entries {
		b, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("ledger: 序列化 entry %d: %w", e.Seq, err)
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// JSONLBytes 账本 JSONL 字节（golden 比对用）。
func (l *Ledger) JSONLBytes() ([]byte, error) {
	var out []byte
	for _, e := range l.entries {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
		out = append(out, '\n')
	}
	return out, nil
}
