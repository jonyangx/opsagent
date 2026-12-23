//go:build ignore

// 负向样例③：包外直接构造 Diagnosis 字面量 —— 字段非导出，必须编译失败。
// 唯一正道是 evidence.NewDiagnosis（refs ≥ 1 且 Claim 非空）。
package main

import (
	"fmt"

	"github.com/wbkunlun/opsagent/internal/evidence"
)

func main() {
	d := evidence.Diagnosis{conclusion: "幻觉结论", refs: nil, gaps: nil}
	fmt.Println(d)
}
