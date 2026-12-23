package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wbkunlun/opsagent/internal/evidence"
	"github.com/wbkunlun/opsagent/internal/tool"
)

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// 归一化对象键序，保留数值精度。
func canonicalDigest(b []byte) (string, error) {
	if !json.Valid(b) {
		return "", fmt.Errorf("快照 JSON 非法")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	data, err := json.Marshal(v)
	return digest(data), err
}

type response struct {
	Tool  string          `json:"tool"`
	Query json.RawMessage `json:"query"`
	SHA   string          `json:"sha256"`
}

type recorder struct {
	tool.Reader
	expected []response
	actual   []response
}

// 预期摘要由随 fixture 提交的独立清单提供，replay 不生成或更新清单。
func newRecorder(dir string, reader tool.Reader) (*recorder, error) {
	b, err := os.ReadFile(filepath.Join(dir, "tool_cache.json"))
	if err != nil {
		return nil, err
	}
	pin, err := os.ReadFile(filepath.Join(dir, "tool_cache.sha256"))
	if err != nil {
		return nil, err
	}
	sum, err := canonicalDigest(b)
	if err != nil || sum != strings.TrimSpace(string(pin)) {
		return nil, fmt.Errorf("工具快照清单摘要不匹配")
	}
	var m struct {
		Version   int        `json:"version"`
		Responses []response `json:"responses"`
	}
	if json.Unmarshal(b, &m) != nil || m.Version != 1 || len(m.Responses) == 0 {
		return nil, fmt.Errorf("工具快照清单版本或内容非法")
	}
	return &recorder{Reader: reader, expected: m.Responses}, nil
}

func (r *recorder) Read(ctx context.Context, q tool.Query) (json.RawMessage, error) {
	data, err := r.Reader.Read(ctx, q)
	if err != nil {
		return nil, err
	}
	key, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	sum, err := canonicalDigest(data)
	if err != nil {
		return nil, err
	}
	r.actual = append(r.actual, response{r.Spec().Name, key, sum})
	return data, nil
}

// 按实际调用次序与落盘观察逐项核对，不能仅凭轨迹内重算的 ProofHash 放行。
func (r *recorder) verify(entries []evidence.Entry) error {
	i := 0
	for _, e := range entries {
		if e.Kind != "observe" && e.Obs == nil {
			continue
		}
		o := e.Obs
		if e.Kind != "observe" || o == nil || i >= len(r.actual) {
			return fmt.Errorf("轨迹第 %d 行观察与调用不匹配", e.Seq)
		}
		call := r.actual[i]
		i++
		q, err := canonicalDigest(o.Query)
		key, keyErr := canonicalDigest(call.Query)
		data, dataErr := canonicalDigest(o.Data)
		if err != nil || keyErr != nil || dataErr != nil || o.Tool != call.Tool || q != key || data != call.SHA || o.ProofHash != evidence.Proof(o.Tool, o.Query, o.Data) {
			return fmt.Errorf("观察 %s 与工具返回不一致", o.ID)
		}
		matches := 0
		for _, snap := range r.expected {
			query, err := canonicalDigest(snap.Query)
			if err == nil && snap.Tool == call.Tool && query == key {
				matches++
				if snap.SHA != data {
					return fmt.Errorf("观察 %s 与冻结快照不一致", o.ID)
				}
			}
		}
		if matches != 1 {
			return fmt.Errorf("观察 %s 快照键缺失或重复", o.ID)
		}
	}
	if i != len(r.actual) {
		return fmt.Errorf("轨迹遗漏工具返回")
	}
	return nil
}
