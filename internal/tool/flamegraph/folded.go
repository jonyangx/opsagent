// 折叠栈文本解析（Brendan Gregg folded stacks 格式）。

package flamegraph

import (
	"fmt"
	"strconv"
	"strings"
)

// errShort 分析输入错误的统一前缀形态（显式失败，不装数据）。
func errShort(msg string) error { return fmt.Errorf("flamegraph: %s", msg) }

// ParseFolded 解析折叠栈文本：每行 "frame_a;frame_b;frame_c <count>"，
// 空行跳过；坏行（缺计数、非法计数、空栈帧、负/零计数）显式报错。
// 返回样本保持输入序（Aggregate 内部再排序）。
func ParseFolded(text string) ([]Sample, error) {
	var out []Sample
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.LastIndex(line, " ")
		if idx <= 0 {
			return nil, errShort(fmt.Sprintf("第 %d 行缺样本计数（期望 \"frames count\"）", i+1))
		}
		count, err := strconv.ParseInt(strings.TrimSpace(line[idx+1:]), 10, 64)
		if err != nil || count <= 0 {
			return nil, errShort(fmt.Sprintf("第 %d 行样本计数非法: %q", i+1, line[idx+1:]))
		}
		var frames []string
		for _, f := range strings.Split(line[:idx], ";") {
			f = strings.TrimSpace(f)
			if f == "" {
				return nil, errShort(fmt.Sprintf("第 %d 行存在空栈帧", i+1))
			}
			frames = append(frames, f)
		}
		out = append(out, Sample{Frames: frames, Count: count})
	}
	if len(out) == 0 {
		return nil, errShort("空折叠栈输入")
	}
	return out, nil
}
