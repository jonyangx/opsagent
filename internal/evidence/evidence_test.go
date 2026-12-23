package evidence

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func fixedClock() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 12, 0, 0, time.UTC)
	return func() time.Time { return t }
}

func q(metric string) tool.Query {
	return tool.Query{Kind: "metric", Target: metric, Filter: map[string]string{"service": "checkout"}}
}

// 架构不变量①：无证据 Diagnosis 在构造层被拒。
func TestNewDiagnosisRejectsNoEvidence(t *testing.T) {
	if _, err := NewDiagnosis("结论", nil, nil); err == nil {
		t.Fatal("无证据结论必须被拒绝")
	}
	if _, err := NewDiagnosis("", []Ref{{ObsID: "obs_0001", Claim: "x"}}, nil); err == nil {
		t.Fatal("空结论必须被拒绝")
	}
	if _, err := NewDiagnosis("结论", []Ref{{ObsID: "obs_0001", Claim: ""}}, nil); err == nil {
		t.Fatal("空 Claim 引用必须被拒绝")
	}
}

// 架构不变量②：Diagnosis 字段非导出——包外（含测试）无法构造带数据的字面量。
// 该保证的编译期验证由 scripts/negative-tests/ 样例③承载；此处验证序列化等价。
func TestDiagnosisMarshalRoundTrip(t *testing.T) {
	d, err := NewDiagnosis("c", []Ref{{ObsID: "obs_0001", Claim: "claim"}}, []string{"gap"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var d2 Diagnosis
	if err := json.Unmarshal(b, &d2); err != nil {
		t.Fatal(err)
	}
	if d2.Conclusion() != "c" || d2.Refs()[0].ObsID != "obs_0001" || d2.Gaps()[0] != "gap" {
		t.Fatalf("round trip 失败: %+v", &d2)
	}
}

// 架构不变量③：账本篡改必须被 Verify 检出。
func TestLedgerVerifyDetectsTamper(t *testing.T) {
	l := NewLedger(fixedClock())
	obs, err := l.Append("telemetry.query", q("m"), json.RawMessage(`{"v":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("干净账本不应报错: %v", err)
	}
	// 篡改数据
	obs.Data = json.RawMessage(`{"v":999}`)
	if err := l.Verify(); err == nil {
		t.Fatal("数据篡改必须被检出")
	}
	// 还原后篡改哈希
	obs.Data = json.RawMessage(`{"v":1}`)
	obs.ProofHash = "deadbeef"
	if err := l.Verify(); err == nil {
		t.Fatal("哈希篡改必须被检出")
	}
}

// 确定性：序号 ID + 注入时钟 + canonical 序列化 → 两次运行字节级一致。
func TestLedgerDeterministicJSONL(t *testing.T) {
	build := func() *Ledger {
		l := NewLedger(fixedClock())
		_, _ = l.Append("telemetry.query", q("a"), json.RawMessage(`{"x":1}`))
		_, _ = l.Append("telemetry.query", q("b"), json.RawMessage(`{"y":2}`))
		d, _ := NewDiagnosis("结论", []Ref{{ObsID: "obs_0001", Claim: "c1"}}, nil)
		l.AppendEntry("conclude", d, "")
		return l
	}
	var b1, b2 bytes.Buffer
	if err := build().WriteJSONL(&b1); err != nil {
		t.Fatal(err)
	}
	if err := build().WriteJSONL(&b2); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatal("两次构建的账本 JSONL 必须字节级一致（确定性红线）")
	}
	if !strings.Contains(b1.String(), `"id":"obs_0001"`) {
		t.Fatalf("序号 ID 不符合 obs_NNNN 形态: %s", b1.String())
	}
}

// 幻觉引用在 Resolve 层报错。
func TestLedgerResolveRejectsUnknownRef(t *testing.T) {
	l := NewLedger(fixedClock())
	_, _ = l.Append("telemetry.query", q("m"), json.RawMessage(`{}`))
	if _, err := l.Resolve(Ref{ObsID: "obs_9999", Claim: "幻觉"}); err == nil {
		t.Fatal("幻觉引用必须被拒绝")
	}
	if _, err := l.Resolve(Ref{ObsID: "obs_0001", Claim: "ok"}); err != nil {
		t.Fatalf("合法引用不应报错: %v", err)
	}
}

// 非观察行（reject/error/material_request）入账与 Verify 兼容性。
func TestAppendEntryVariants(t *testing.T) {
	l := NewLedger(fixedClock())
	l.AppendEntry("reject", nil, "幻觉引用")
	l.AppendEntry("material_request", nil, "索取发布单")
	d, _ := NewDiagnosis("c", []Ref{{ObsID: "obs_0001", Claim: "x"}}, nil)
	l.AppendEntry("conclude", d, "")
	if len(l.Entries()) != 3 {
		t.Fatalf("账本应 3 行，实得 %d", len(l.Entries()))
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("非观察行不应参与 Proof 校验: %v", err)
	}
	if l.Entries()[0].Kind != "reject" || l.Entries()[2].Diag == nil {
		t.Fatal("行序与载荷不符")
	}
}

// nil Diagnosis 序列化为 null；空 ObsID 引用被拒。
func TestNilDiagnosisMarshalAndEmptyRef(t *testing.T) {
	var d *Diagnosis
	b, err := json.Marshal(d)
	if err != nil || string(b) != "null" {
		t.Fatalf("nil Diagnosis 应序列化为 null: %s %v", b, err)
	}
	l := NewLedger(fixedClock())
	if _, err := l.Resolve(Ref{ObsID: "", Claim: "x"}); err == nil {
		t.Fatal("空 ObsID 引用必须被拒")
	}
}

// Query map 键序不影响 ProofHash（canonical 的意义所在）。
func TestProofIndependentOfMapOrder(t *testing.T) {
	q1 := tool.Query{Kind: "metric", Target: "m", Filter: map[string]string{"a": "1", "b": "2"}}
	q2 := tool.Query{Kind: "metric", Target: "m", Filter: map[string]string{"b": "2", "a": "1"}}
	bq1, _ := json.Marshal(q1)
	bq2, _ := json.Marshal(q2)
	if Proof("t", bq1, []byte("{}")) != Proof("t", bq2, []byte("{}")) {
		t.Fatal("键序不同的等价 Query 必须产出相同 ProofHash")
	}
}

func TestInvalidDiagnosisJSON(t *testing.T) {
	for _, input := range []string{`null`, `{}`, `{"conclusion":"x","refs":[]}`, `{"conclusion":"x","refs":[{"obs_id":"obs_0001","claim":""}]}`, `{"conclusion":"x","refs":[{"obs_id":"obs_0001","claim":" "}]}`} {
		var d Diagnosis
		if json.Unmarshal([]byte(input), &d) == nil || d.Validate() == nil {
			t.Errorf("accepted %s", input)
		}
	}
}
