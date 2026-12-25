// 火焰图工具的离线数据供给（fixture 探针）与工具自描述。

package flamegraph

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// 支持的输入格式（Query.Filter["format"]；缺省 folded）。
const (
	FormatFolded = "folded"
	FormatPprof  = "pprof"
)

// FixtureProbe 离线剖析探针：<root>/profile/<target>.folded 或 <target>.pprof.gz。
// Requirements 零值——纯数据分析通道，跨平台；真实剖析采集是后续受控验证单。
type FixtureProbe struct {
	Root string // fixture 目录（如 eval/fixtures/host-cpu-saturation）
}

// NewFixtureProbe 构造离线剖析探针。
func NewFixtureProbe(root string) *FixtureProbe { return &FixtureProbe{Root: root} }

// Spec 工具自描述（工具清单唯一事实源）。
func (p *FixtureProbe) Spec() tool.Spec {
	return tool.Spec{
		Name:     "flamegraph.analyze",
		Desc:     "只读火焰图分析：folded/pprof 输入 → 结构化火焰图 JSON（可入证据账本）",
		Perm:     tool.PermReadOnly,
		Fallback: tool.Fallback{OnError: "abort", MaxRetries: 0},
	}
}

// Check 预检：profile 数据目录存在且可读。
func (p *FixtureProbe) Check(_ context.Context) error {
	fi, err := os.Stat(filepath.Join(p.Root, "profile"))
	if err != nil {
		return fmt.Errorf("flamegraph: 读 profile 目录: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("flamegraph: %s 不是目录", filepath.Join(p.Root, "profile"))
	}
	return nil
}

// Collect 加载并聚合：kind=profile、target=剖析名、filter["format"]=folded|pprof。
// 输出是确定性结构化 JSON（无时间戳；children/top 排序见 Aggregate）。
func (p *FixtureProbe) Collect(_ context.Context, q tool.Query) (json.RawMessage, error) {
	if q.Kind != "profile" {
		return nil, fmt.Errorf("flamegraph: flamegraph.analyze 只接受 kind=profile，实得 %q", q.Kind)
	}
	if q.Target == "" {
		return nil, fmt.Errorf("flamegraph: target 必填（profile 名）")
	}
	format := FormatFolded
	if f, ok := q.Filter["format"]; ok {
		format = f
	}
	var samples []Sample
	var units, source string
	switch format {
	case FormatFolded:
		raw, err := os.ReadFile(filepath.Join(p.Root, "profile", q.Target+".folded"))
		if err != nil {
			return nil, fmt.Errorf("flamegraph: 读 folded fixture: %w", err)
		}
		samples, err = ParseFolded(string(raw))
		if err != nil {
			return nil, err
		}
		source, units = "folded", "count"
	case FormatPprof:
		raw, err := os.ReadFile(filepath.Join(p.Root, "profile", q.Target+".pprof.gz"))
		if err != nil {
			return nil, fmt.Errorf("flamegraph: 读 pprof fixture: %w", err)
		}
		samples, units, err = DecodePprofGzip(raw)
		if err != nil {
			return nil, err
		}
		source = "pprof"
	default:
		return nil, fmt.Errorf("flamegraph: 非法 format %q（仅 %s|%s）", format, FormatFolded, FormatPprof)
	}
	prof, err := Aggregate(source, units, samples)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(prof)
	if err != nil {
		return nil, err
	}
	return b, nil
}
