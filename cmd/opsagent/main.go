// opsagent：面向生产环境的只读 RCA 骨架 CLI。
//
// 子命令：
//
//	diagnose <fixtureDir> --runbook <yaml>  执行一次确定性 RCA 会话
//	replay [-update] <casesDir...>          回放评测（CI 门禁）
//	runbook-validate --runbook <yaml>       Runbook 静态校验
//	audit verify <events.jsonl>             事件哈希链验证
//
// cmd 层是唯一允许使用真实时钟的边界（internal 全部注入，确定性红线）。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/wbkunlun/opsagent/internal/eval"
	"github.com/wbkunlun/opsagent/internal/eval/harness"
	"github.com/wbkunlun/opsagent/internal/incident"
	"github.com/wbkunlun/opsagent/internal/rca"
	"github.com/wbkunlun/opsagent/internal/runbook"
	"github.com/wbkunlun/opsagent/internal/store"
	"github.com/wbkunlun/opsagent/internal/tool"
	"github.com/wbkunlun/opsagent/internal/tool/telemetry"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "version", "--version":
		fmt.Println("opsagent", version)
	case "diagnose":
		err = cmdDiagnose(os.Args[2:])
	case "replay":
		err = cmdReplay(os.Args[2:])
	case "runbook-validate":
		err = cmdRunbookValidate(os.Args[2:])
	case "audit":
		err = cmdAudit(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "opsagent: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  opsagent version
  opsagent diagnose <fixtureDir> --runbook <yaml> [--runs runs]
  opsagent replay [-update] [--root <repoRoot>] <casesDir...>
  opsagent runbook-validate --runbook <yaml> [--fixtures <dir>]
  opsagent audit verify <events.jsonl>
`)
}

// realClock cmd 边界的真实时钟（internal 禁用，此处唯一放行点）。
func realClock() time.Time { return time.Now() }

func cmdDiagnose(args []string) error {
	var positional []string
	var runbookPath, runsDir string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--runbook":
			i++
			runbookPath = args[i]
		case "--runs":
			i++
			runsDir = args[i]
		default:
			positional = append(positional, args[i])
		}
	}
	if len(positional) < 1 {
		return fmt.Errorf("diagnose: 缺 fixtureDir")
	}
	if runbookPath == "" {
		runbookPath = "runbooks/checkout-latency.yaml"
	}
	if runsDir == "" {
		runsDir = "runs"
	}
	fixtureDir := positional[0]

	incData, err := os.ReadFile(filepath.Join(fixtureDir, "incident.json"))
	if err != nil {
		return err
	}
	var inc incident.Incident
	if err := json.Unmarshal(incData, &inc); err != nil {
		return err
	}
	reg, err := tool.NewRegistry(telemetry.NewReader(&telemetry.FileSource{Root: fixtureDir}))
	if err != nil {
		return err
	}
	rb, err := runbook.LoadFile(runbookPath)
	if err != nil {
		return err
	}
	if err := rb.Validate(reg); err != nil {
		return err
	}

	runID := "run-" + realClock().UTC().Format("20060102-150405")
	sess := rca.NewSession(inc, reg, tool.NewGate(tool.AutonomyInvestigate), runbook.AsPlanner(rb),
		rca.Budget{MaxSteps: 6, MaxToolErrors: 2, MaxWall: 0}, realClock)
	sess.WithAudit(&store.JSONLStore{Dir: runsDir}, runID)

	res, rerr := sess.Run(mustCtx())
	if rerr != nil {
		return fmt.Errorf("diagnose: 引擎错误: %w", rerr)
	}
	if res == nil || res.Diagnosis == nil {
		return fmt.Errorf("diagnose: 无诊断（诚实失败）")
	}

	tracePath := filepath.Join(runsDir, runID+".jsonl")
	trace, err := res.Ledger.JSONLBytes()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tracePath, trace, 0o644); err != nil {
		return err
	}

	out := struct {
		Incident   string            `json:"incident"`
		Conclusion string            `json:"conclusion"`
		Refs       []evidenceRefJSON `json:"refs"`
		Gaps       []string          `json:"gaps"`
		Steps      int               `json:"steps"`
		TraceFile  string            `json:"trace_file"`
	}{inc.ID, res.Diagnosis.Conclusion(), nil, res.Diagnosis.Gaps(), res.Steps, tracePath}
	for _, r := range res.Diagnosis.Refs() {
		out.Refs = append(out.Refs, evidenceRefJSON{ObsID: r.ObsID, Claim: r.Claim})
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return nil
}

type evidenceRefJSON struct {
	ObsID string `json:"obs_id"`
	Claim string `json:"claim"`
}

func mustCtx() context.Context { return context.Background() }

func cmdReplay(args []string) error {
	update := false
	root := "."
	var dirs []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-update":
			update = true
		case "--root":
			i++
			root = args[i]
		default:
			dirs = append(dirs, args[i])
		}
	}
	if len(dirs) == 0 {
		dirs = []string{filepath.Join(root, "eval", "cases")}
	}
	var cases []eval.Case
	for _, d := range dirs {
		cs, err := eval.LoadCases(d)
		if err != nil {
			return err
		}
		cases = append(cases, cs...)
	}
	reports, ok := harness.Run(mustCtx(), cases, harness.Options{Root: root, UpdateGolden: update})
	fmt.Print(harness.PrintReport(reports))
	verb := "回放"
	if update {
		verb = "golden 更新"
	}
	fmt.Printf("%s结果：%s（%d 用例）\n", verb, passWord(ok), len(reports))
	if !ok {
		return fmt.Errorf("replay: 套件红（任一用例失败即红，无百分比）")
	}
	return nil
}

func passWord(ok bool) string {
	if ok {
		return "绿"
	}
	return "红"
}

func cmdRunbookValidate(args []string) error {
	var runbookPath, fixtureDir string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--runbook":
			i++
			runbookPath = args[i]
		case "--fixtures":
			i++
			fixtureDir = args[i]
		}
	}
	if runbookPath == "" {
		return fmt.Errorf("runbook-validate: 缺 --runbook")
	}
	if fixtureDir == "" {
		fixtureDir = filepath.Join("eval", "fixtures", "checkout-deploy")
	}
	reg, err := tool.NewRegistry(telemetry.NewReader(&telemetry.FileSource{Root: fixtureDir}))
	if err != nil {
		return err
	}
	rb, err := runbook.LoadFile(runbookPath)
	if err != nil {
		return err
	}
	if err := rb.Validate(reg); err != nil {
		return err
	}
	fmt.Printf("runbook %s 校验通过（%d 步，工具均已注册）\n", runbookPath, len(rb.Steps))
	return nil
}

func cmdAudit(args []string) error {
	if len(args) < 2 || args[0] != "verify" {
		return fmt.Errorf("audit: 仅支持 verify <events.jsonl>")
	}
	if err := store.Verify(args[1]); err != nil {
		return fmt.Errorf("audit verify: %w", err)
	}
	fmt.Printf("audit verify: %s 事件链完整\n", args[1])
	return nil
}
