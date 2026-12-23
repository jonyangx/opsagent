//go:build ignore

// 负向样例①：包外伪造 exec.Approval —— 字段非导出，必须编译失败。
package main

import (
	"fmt"

	"github.com/wbkunlun/opsagent/internal/exec"
)

func main() {
	a := exec.Approval{id: "forged", approver: "attacker", planHash: "x"}
	fmt.Println(a)
}
