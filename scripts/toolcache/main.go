// toolcache 生成 fixture 的工具快照清单（tool_cache.json + .sha256）。
//
// fixture 演进工具链：新增/修改用例后运行本命令重建清单，再以 replay -update
// 刷新 golden（差异原因须写入 PR）。生成逻辑在 harness.GenerateManifest——
// 与 replay 核对共用同一套 Reader 映射与 canonical 摘要，生成与核对不互洽
// 即回放红灯，清单不可能凭空捏造。
//
// 用法（仓库根）：
//
//	go run ./scripts/toolcache -root . -cases eval/cases
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wbkunlun/opsagent/internal/eval"
	"github.com/wbkunlun/opsagent/internal/eval/harness"
)

func main() {
	root := flag.String("root", ".", "仓库根（fixture/runbook 相对基准）")
	casesDir := flag.String("cases", "eval/cases", "用例目录")
	flag.Parse()
	cs, err := eval.LoadCases(filepath.Join(*root, *casesDir))
	if err != nil {
		fmt.Fprintf(os.Stderr, "toolcache: %v\n", err)
		os.Exit(1)
	}
	if err := harness.GenerateManifest(*root, cs); err != nil {
		fmt.Fprintf(os.Stderr, "toolcache: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("toolcache: 清单已生成（%d 用例）\n", len(cs))
}
