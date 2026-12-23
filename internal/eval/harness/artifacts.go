package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wbkunlun/opsagent/internal/evidence"
)

// writeTrace 在本轮独立目录写入并回读，逐行验证而非只检查整段 JSON。
func writeTrace(path string, l *evidence.Ledger) ([]byte, []evidence.Entry, error) {
	b, err := l.JSONLBytes()
	if err != nil {
		return nil, nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	if err = os.WriteFile(path, b, 0o644); err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Equal(data, b) || len(data) == 0 {
		return nil, nil, fmt.Errorf("轨迹为空或回读不一致")
	}
	var rows []evidence.Entry
	for line := range bytes.SplitSeq(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		var e evidence.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, nil, err
		}
		if e.Seq != len(rows)+1 || e.Kind == "" {
			return nil, nil, fmt.Errorf("轨迹行非法 seq=%d", e.Seq)
		}
		rows = append(rows, e)
	}
	return data, rows, nil
}

// report.json 是发布完成标志。先校验暂存内容，最后替换报告，不删除调用方目录中的其他文件。
func publish(stage, out string, reports []Report) error {
	b, err := json.MarshalIndent(reports, "", "  ")
	if err != nil {
		return err
	}
	report := filepath.Join(stage, "report.json")
	if err = os.WriteFile(report, append(b, '\n'), 0o644); err != nil {
		return err
	}
	for _, r := range reports {
		if err = os.MkdirAll(filepath.Dir(r.TraceFile), 0o755); err != nil {
			return err
		}
	}
	dst := filepath.Join(out, "report.json")
	for _, r := range reports {
		for _, path := range []string{r.TraceFile, r.AuditFile} {
			if err = os.Rename(filepath.Join(stage, r.Case, filepath.Base(path)), path); err != nil {
				return err
			}
		}
	}
	return os.Rename(report, dst)
}
