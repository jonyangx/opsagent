package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wbkunlun/opsagent/internal/eval"
	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
)

const root = "../../.."

func casesAt(t *testing.T, dir string) []eval.Case {
	t.Helper()
	cs, err := eval.LoadCases(filepath.Join(root, "eval/cases", dir))
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestReplay(t *testing.T) {
	opts := Options{Root: root, OutDir: t.TempDir()}
	reports, ok := Run(t.Context(), casesAt(t, ""), opts)
	if !ok || !strings.Contains(PrintReport(reports), "[PASS] selftest-no-evidence") || !strings.Contains(PrintReport(reports), "[PASS] checkout-deploy-latency") {
		t.Fatal(PrintReport(reports))
	}
	var saved []Report
	b, err := os.ReadFile(filepath.Join(opts.OutDir, "report.json"))
	if err != nil || json.Unmarshal(b, &saved) != nil || !reflect.DeepEqual(saved, reports) {
		t.Fatal("persisted report mismatch", err)
	}
	for _, r := range saved {
		if err := store.Verify(r.AuditFile); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(r.TraceFile)
		if err != nil || len(b) == 0 || fmt.Sprintf("%x", sha256.Sum256(b)) != r.ChainDigest {
			t.Fatal(r, err)
		}
	}
}

// 每个变体必须到达预定路径，再因未满足反例而红。加载或落盘失败不算成功。
func TestVariants(t *testing.T) {
	want := map[string]string{
		"variant-budget":     rca.ErrBudgetExhausted.Error(),
		"variant-tool-error": `rca: tool telemetry.query 失败: telemetry: kind "trace" 骨架期无数据源`,
		"variant-legal-ref":  "",
	}
	for _, c := range casesAt(t, "variants") {
		reason, found := want[c.Name]
		if !found {
			t.Fatal(c.Name)
		}
		delete(want, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			if c.Expect == nil || c.Expect.AssertionFails != eval.AssertEvidence || c.Expect.ObsID != "obs_9999" {
				t.Fatal("variant lost its rejection target")
			}
			dir := t.TempDir()
			rs, ok := Run(t.Context(), []eval.Case{c}, Options{Root: root, OutDir: dir})
			r := rs[0]
			if ok || r.Pass || r.ChainDigest == "" || len(r.Results) != 1 || r.Results[0].Kind != eval.AssertEvidence || r.Results[0].Pass {
				t.Fatal(PrintReport(rs))
			}
			if !strings.HasPrefix(r.Err, reason) || (reason == "" && r.Err != "") {
				t.Fatal(PrintReport(rs))
			}
			if _, err := os.Stat(filepath.Join(dir, "report.json")); !os.IsNotExist(err) {
				t.Fatal("failed suite published")
			}
			if c.Name == "variant-legal-ref" {
				// 去掉反例期望，确认这条轨迹确实产生了可解析的合法诊断。
				c.Expect = nil
				c.Assert = []eval.Assertion{{Kind: eval.AssertDiagnosis}, {Kind: eval.AssertEvidence}}
				if positive, pass := Run(t.Context(), []eval.Case{c}, Options{Root: root, OutDir: t.TempDir()}); !pass {
					t.Fatal(PrintReport(positive))
				}
			}
		})
	}
	if len(want) != 0 {
		t.Fatal("missing variants", want)
	}
}

func TestAuditFailureOverridesExpectedRejection(t *testing.T) {
	for _, c := range casesAt(t, "") {
		t.Run(c.Name, func(t *testing.T) {
			stage := t.TempDir()
			audit := store.JSONLStore{Dir: filepath.Join(stage, c.Name)}
			// 用目录占据事件文件路径，稳定触发追加失败，保留写 trace 的权限。
			if err := os.MkdirAll(audit.EventPath(c.Name), 0o700); err != nil {
				t.Fatal(err)
			}
			r := runCase(t.Context(), c, Options{Root: root, OutDir: t.TempDir()}, stage)
			if r.Pass || !strings.Contains(r.Err, rca.ErrAuditWrite.Error()) || r.TraceFile != "" || r.AuditFile != "" {
				t.Fatal(r)
			}
			if c.Expect != nil && !strings.Contains(r.Err, c.Expect.ObsID) {
				t.Fatal("lost original rejection", r)
			}
		})
	}
}

func TestRejectRequiresMatchingTrace(t *testing.T) {
	ref := evidence.Ref{ObsID: "obs_9999", Claim: "x"}
	d, err := evidence.NewDiagnosis("x", []evidence.Ref{ref}, nil)
	if err != nil {
		t.Fatal(err)
	}
	missing := &evidence.MissingRefError{Ref: ref}
	row := evidence.Entry{Kind: "reject", Note: missing.Error(), Diag: d}
	if !rejected(ref.ObsID, missing, []evidence.Entry{row}) || rejected(ref.ObsID, errors.New(missing.Error()), []evidence.Entry{row}) {
		t.Fatal("wrong error classification")
	}
	for _, rows := range [][]evidence.Entry{nil, {{Kind: "reject"}}, {{Kind: "conclude"}, row}, {{Obs: &evidence.Observation{ID: ref.ObsID}}, row}} {
		if rejected(ref.ObsID, missing, rows) {
			t.Fatal("accepted", rows)
		}
	}
}

func TestTraceFailure(t *testing.T) {
	l := evidence.NewLedger(evalClock)
	dir := t.TempDir()
	path := filepath.Join(dir, "test")
	if _, _, err := writeTrace(path, l); err == nil {
		t.Fatal("empty")
	}
	l.AppendEntry("error", nil, "test")
	for _, p := range []string{dir, filepath.Join(path, "blocked")} {
		if _, _, err := writeTrace(p, l); err == nil {
			t.Fatal("accepted unwritable path", p)
		}
	}
	if _, err := l.Append("x", tool.Query{}, json.RawMessage("{")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeTrace(path, l); err == nil {
		t.Fatal("accepted invalid JSON")
	}
}

func TestPublicationFailures(t *testing.T) {
	cs := casesAt(t, "")
	for _, path := range []string{".", cs[0].Name, filepath.Join(cs[0].Name, "trace.jsonl"), "report.json"} {
		dir := filepath.Join(t.TempDir(), "out")
		dst := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, ".jsonl") || path == "report.json" {
			if err := os.MkdirAll(filepath.Join(dst, "blocked"), 0o700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(dst, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if rs, ok := Run(t.Context(), cs, Options{Root: root, OutDir: dir}); ok {
			t.Fatal(rs)
		}
	}
}

func TestCaseFailures(t *testing.T) {
	cs := casesAt(t, "")
	for _, bad := range [][]eval.Case{nil, {cs[0], cs[0]}, {{Name: "../escape"}}, {{Name: "no-fixture"}}} {
		if _, ok := Run(t.Context(), bad, Options{Root: root, OutDir: t.TempDir()}); ok {
			t.Fatal(bad)
		}
	}
	c := cs[0]
	c.Assert = []eval.Assertion{
		{Kind: eval.AssertCites},
		{Kind: eval.AssertCites, Args: map[string]any{"token": "absent"}},
		{Kind: eval.AssertMaxSteps},
		{Kind: eval.AssertMaxSteps, Args: map[string]any{"at_most": float64(1)}},
		{Kind: eval.AssertGoldenTrace},
		{Kind: eval.AssertGoldenTrace, Args: map[string]any{"golden": "absent"}},
		{Kind: eval.AssertGoldenTrace, Args: map[string]any{"golden": "README.md"}},
	}
	rs, ok := Run(t.Context(), []eval.Case{c}, Options{Root: root, OutDir: t.TempDir()})
	if ok || len(rs[0].Results) != len(c.Assert) {
		t.Fatal(rs)
	}
	for _, ar := range rs[0].Results {
		if ar.Pass || ar.Detail == "" {
			t.Fatal(ar)
		}
	}
	c.Budget.MaxSteps = 1
	if _, ok := Run(t.Context(), []eval.Case{c}, Options{Root: root, OutDir: t.TempDir()}); ok {
		t.Fatal("unexpected engine error accepted")
	}
}

// namedReader 提供确定 Spec 的最小 Reader（recorder 内嵌非 nil 才可核对）。
type namedReader struct {
	tool.Reader
	name string
}

func (n namedReader) Spec() tool.Spec {
	return tool.Spec{Name: n.name, Perm: tool.PermReadOnly, Fallback: tool.Fallback{OnError: "abort"}}
}

func TestSnapshotMismatch(t *testing.T) {
	q := json.RawMessage(`{"a":1,"b":2}`)
	data := json.RawMessage(`{"n":1}`)
	call := response{"tool", q, digest(data)}
	r := recorder{Reader: namedReader{name: "tool"}, actual: []response{call}, expected: []response{{"tool", json.RawMessage(`{"b":2,"a":1}`), call.SHA}}}
	obs := &evidence.Observation{Tool: "tool", Query: q, Data: data, ProofHash: evidence.Proof("tool", q, data)}
	rows := []evidence.Entry{{Kind: "observe", Obs: obs}}
	if err := r.verify(rows); err != nil {
		t.Fatal(err)
	}
	if r.verify(nil) == nil || r.verify(append(rows, rows...)) == nil {
		t.Fatal("missing or extra call")
	}
	obs.Data = json.RawMessage(`{"n":2}`)
	obs.ProofHash = evidence.Proof("tool", q, obs.Data)
	if r.verify(rows) == nil {
		t.Fatal("tampered trace")
	}
	r.actual[0].SHA = digest(obs.Data)
	if r.verify(rows) == nil {
		t.Fatal("tampered tool and trace")
	}
	r.expected = nil
	if r.verify(rows) == nil {
		t.Fatal("missing key")
	}
}

func TestBadManifest(t *testing.T) {
	dir := t.TempDir()
	for _, file := range []string{"", "tool_cache.json", "tool_cache.sha256"} {
		if file != "" {
			if err := os.WriteFile(filepath.Join(dir, file), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := newRecorders(dir, nil); err == nil {
			t.Fatal("missing or invalid manifest accepted")
		}
	}
}

// 清单漂移：manifest 含未构造工具名 → 红灯（多工具 fixture 演进的漂移检测）。
func TestManifestDrift(t *testing.T) {
	dir := t.TempDir()
	if err := writeManifest(dir, []response{{Tool: "ghost.query", Query: json.RawMessage(`{"kind":"metric"}`), SHA: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := newRecorders(dir, []tool.Reader{namedReader{name: "real.query"}}); err == nil {
		t.Fatal("清单含未注册工具必须拒绝")
	}
	// 合法：清单条目全部落在已构造工具内
	if err := writeManifest(dir, []response{{Tool: "real.query", Query: json.RawMessage(`{"kind":"metric"}`), SHA: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := newRecorders(dir, []tool.Reader{namedReader{name: "real.query"}}); err != nil {
		t.Fatalf("合法清单不应拒绝: %v", err)
	}
}

// BuildReaders：token→Reader 唯一映射（组合根）的契约。
func TestBuildReaders(t *testing.T) {
	dir := filepath.Join(root, "eval/fixtures/host-cpu-saturation")
	rs, err := BuildReaders(dir, []string{"telemetry"}, nil)
	if err != nil || len(rs) != 1 || rs[0].Spec().Name != "telemetry.query" {
		t.Fatalf("telemetry token: %v", err)
	}
	rs, err = BuildReaders(dir, []string{"host", "flamegraph"}, nil)
	if err != nil || len(rs) != 2 || rs[0].Spec().Name != "host.probe" || rs[1].Spec().Name != "flamegraph.analyze" {
		t.Fatalf("host/flamegraph tokens: %v", err)
	}
	// host 探针实现 Preflighter 且在 fixture 域齐备时预检通过
	pf, ok := rs[0].(tool.Preflighter)
	if !ok {
		t.Fatal("host Reader 必须实现 tool.Preflighter")
	}
	if err := pf.Check(t.Context()); err != nil {
		t.Fatalf("fixture 域齐备 Check 应通过: %v", err)
	}
	if _, err := BuildReaders(dir, []string{"nope"}, nil); err == nil {
		t.Fatal("未知 token 必须拒绝")
	}
	if _, err := BuildReaders(dir, []string{"host"}, []string{"gpu"}); err == nil {
		t.Fatal("非法探针域必须拒绝")
	}
}

// 生成与入库一致（不变量）：GenerateManifest 对仓库用例集的输出必须与
// 随 fixture 入库的清单字节一致——清单不可能与 Reader 映射漂移。
func TestGenerateManifestMatchesRepo(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"eval/fixtures", "eval/cases", "runbooks"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS(filepath.Join(root, name))); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := eval.LoadCases(filepath.Join(dir, "eval/cases"))
	if err != nil {
		t.Fatal(err)
	}
	if err := GenerateManifest(dir, cs); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "eval/fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, f := range []string{"tool_cache.json", "tool_cache.sha256"} {
			got, err := os.ReadFile(filepath.Join(dir, "eval/fixtures", e.Name(), f))
			if err != nil {
				t.Fatalf("%s/%s: %v", e.Name(), f, err)
			}
			want, err := os.ReadFile(filepath.Join(root, "eval/fixtures", e.Name(), f))
			if err != nil {
				t.Fatalf("%s/%s: %v", e.Name(), f, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s/%s 与入库清单不一致（先跑 make toolcache 或 scripts/toolcache 重建）", e.Name(), f)
			}
		}
	}
}

func TestFrozenSourceAndStaleReport(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"eval/fixtures", "eval/cases", "runbooks"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS(filepath.Join(root, name))); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want bool, detail string) {
		t.Helper()
		reports, ok := Run(t.Context(), casesAt(t, ""), Options{Root: dir})
		if ok != want || !strings.Contains(PrintReport(reports), detail) {
			t.Fatal(PrintReport(reports))
		}
		_, err := os.Stat(filepath.Join(dir, "eval/out/report.json"))
		if (want && err != nil) || (!want && !os.IsNotExist(err)) {
			t.Fatalf("stale or missing report: %v", err)
		}
	}
	run(true, "obs_9999")
	// 单独修改来源。即使账本与证明均由同一份改值数据生成，也必须在 golden 之前拒绝。
	for file, detail := range map[string]string{
		"metrics.json":      "与冻结快照不一致",
		"tool_cache.json":   "清单摘要不匹配",
		"tool_cache.sha256": "清单摘要不匹配",
	} {
		path := filepath.Join(dir, "eval/fixtures/checkout-deploy", file)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(false, detail)
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		run(true, "obs_9999")
	}
}
