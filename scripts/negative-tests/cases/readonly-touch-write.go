//go:build ignore

// 负向样例④：只读路径上的写入口 —— Registry/Session 无任何 Mutator/Apply 暴露，
// 引用不存在的方法必须编译失败（API 面即护栏）。
package main

import (
	"fmt"

	"github.com/wbkunlun/opsagent/internal/tool"
)

func main() {
	reg, err := tool.NewRegistry()
	if err != nil {
		return
	}
	// 不存在 RegisterMutator / Apply / Exec 等任何写入口
	reg.RegisterMutator(nil)
	fmt.Println("never reached")
}
