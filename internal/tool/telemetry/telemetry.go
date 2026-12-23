// Package telemetry 是骨架期唯一落地的只读工具：telemetry.query。
//
// Source 抽象数据源：FileSource 读脱敏 fixtures（真实 Prometheus/Loki/变更系统
// 只留接口位，按「接口只在首个真实实现时扩」原则，首个真实源落地时再拆 Reader）。
// 读取返回 canonical JSON（unmarshal→remarshal，键排序、无空白），
// 保证 ProofHash 与 golden 轨迹与 fixture 文件排版无关。
package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wbkunlun/opsagent/internal/tool"
)

// Source 数据源抽象。
type Source interface {
	Query(ctx context.Context, q tool.Query) (json.RawMessage, error)
}

// FileSource 从目录读取 fixtures：<root>/<kind>.json（metric→metrics.json 等）。
type FileSource struct {
	Root string
}

// fileByKind kind → fixture 文件名（枚举校验与文件映射的单一事实源）。
func fileByKind(kind string) (string, bool) {
	switch kind {
	case "metric", "change":
		return "metrics.json", true // change 事件与指标时间线同文件承载（骨架期）
	case "log":
		return "logs.json", true
	case "event":
		return "events.json", true
	case "topology":
		return "topology.json", true
	default:
		// "trace" 骨架期无 fixture：显式不支持，返回错误（诚实边界）
		return "", false
	}
}

// Query 读 fixture 并返回 canonical JSON。
func (fs *FileSource) Query(_ context.Context, q tool.Query) (json.RawMessage, error) {
	name, ok := fileByKind(q.Kind)
	if !ok {
		return nil, fmt.Errorf("telemetry: kind %q 骨架期无数据源（诚实失败）", q.Kind)
	}
	raw, err := os.ReadFile(filepath.Join(fs.Root, name))
	if err != nil {
		return nil, fmt.Errorf("telemetry: 读 fixture %s: %w", name, err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("telemetry: fixture %s 非法 JSON: %w", name, err)
	}
	b, err := json.Marshal(v) // canonical：map 键排序、无空白
	if err != nil {
		return nil, err
	}
	return b, nil
}

// Reader 实现 tool.Reader 的遥测只读工具。
type Reader struct {
	src Source
}

// NewReader 构造（唯一落地工具：telemetry.query，read_only，abort）。
func NewReader(src Source) *Reader { return &Reader{src: src} }

// Spec 工具自描述（工具清单的唯一事实源，不进文档）。
func (r *Reader) Spec() tool.Spec {
	return tool.Spec{
		Name:     "telemetry.query",
		Desc:     "只读遥测查询：metric/log/trace/event/topology/change",
		Perm:     tool.PermReadOnly,
		Fallback: tool.Fallback{OnError: "abort", MaxRetries: 0},
	}
}

// Read 执行查询（kind 枚举在 Source.fileByKind 校验，Parse/Validate 期即拒）。
func (r *Reader) Read(ctx context.Context, q tool.Query) (json.RawMessage, error) {
	if !q.ValidKind() {
		return nil, fmt.Errorf("telemetry: 非法 query kind %q", q.Kind)
	}
	return r.src.Query(ctx, q)
}
