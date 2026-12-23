// Package store 是审计落盘层：执行事件独立哈希链（拒绝行为与证据结论同等可复核）。
//
// 两条流（safety 方案嫁接）：
//   - 证据链：evidence.Ledger → runs/<runID>.jsonl（ProofHash 锚点，WriteJSONL）
//   - 事件流：本包 events JSONL（独立 Seq+Hash 链），opsagent audit verify 重算验证
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// EventKind 执行事件类型。
type EventKind string

// 执行事件类型常量。
const (
	EventRunStart    EventKind = "run_start"
	EventGateDeny    EventKind = "gate_deny"        // 自治×权限二道闸拒绝
	EventEngineError EventKind = "engine_error"     // 引擎不变量触发
	EventMaterialReq EventKind = "material_request" // 资料索取留痕
	EventRunEnd      EventKind = "run_end"
)

// Event 审计事件行。
type Event struct {
	Seq   int       `json:"seq"`
	At    time.Time `json:"at"`
	RunID string    `json:"run_id,omitempty"`
	Kind  EventKind `json:"kind"`
	Note  string    `json:"note,omitempty"`
	Hash  string    `json:"hash"` // 链式：sha256(prev_hash + canonical(event without Hash))
}

// JSONLStore 事件流 JSONL 落盘（events/<runID>.events.jsonl）。
type JSONLStore struct {
	Dir string // 根目录，如 "runs"
}

// canonicalEvent 计算（不含 Hash 字段自身的）链式哈希。
func canonicalEvent(prev string, seq int, at time.Time, runID string, kind EventKind, note string) string {
	blob, _ := json.Marshal(struct {
		Prev  string    `json:"prev"`
		Seq   int       `json:"seq"`
		At    time.Time `json:"at"`
		RunID string    `json:"run_id"`
		Kind  EventKind `json:"kind"`
		Note  string    `json:"note"`
	}{Prev: prev, Seq: seq, At: at, RunID: runID, Kind: kind, Note: note})
	h := sha256.Sum256(blob)
	return hex.EncodeToString(h[:])
}

// AppendEvent 追加事件（生成 Seq 与链式 Hash）。concurrency: 骨架期单进程串行，无锁。
func (s *JSONLStore) AppendEvent(at time.Time, e Event) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	_, seq, prev, err := LoadEvents(s.EventPath(e.RunID))
	if err != nil {
		return err
	}
	e.Seq = seq + 1
	e.At = at
	e.Hash = canonicalEvent(prev, e.Seq, e.At, e.RunID, e.Kind, e.Note)
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.EventPath(e.RunID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr != nil {
		return werr
	} else if cerr != nil {
		return cerr
	}
	return nil
}

// EventPath 返回指定会话的审计文件路径。
func (s *JSONLStore) EventPath(runID string) string {
	name := fmt.Sprintf("%s.events.jsonl", runID)
	if runID == "" {
		name = "events.jsonl"
	}
	return filepath.Join(s.Dir, name)
}

// LoadEvents 读回事件链：返回事件、下一 Seq、尾哈希（空链尾哈希为 genesis）。
func LoadEvents(path string) ([]Event, int, string, error) {
	const genesis = "genesis"
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, genesis, nil
		}
		return nil, 0, "", err
	}
	var evs []Event
	rest := data
	for len(rest) > 0 {
		idx := -1
		for i, c := range rest {
			if c == '\n' {
				idx = i
				break
			}
		}
		var line []byte
		if idx < 0 {
			line, rest = rest, nil
		} else {
			line, rest = rest[:idx], rest[idx+1:]
		}
		if len(line) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, 0, "", fmt.Errorf("store: 事件行解析失败: %w", err)
		}
		evs = append(evs, e)
	}
	prev := genesis
	next := 0
	for _, e := range evs {
		if e.Seq != next+1 {
			return evs, next, prev, fmt.Errorf("store: 事件链 Seq 断裂（期望 %d 实得 %d）", next+1, e.Seq)
		}
		want := canonicalEvent(prev, e.Seq, e.At, e.RunID, e.Kind, e.Note)
		if want != e.Hash {
			return evs, next, prev, fmt.Errorf("store: 事件 %d 哈希链断裂（篡改或损坏）", e.Seq)
		}
		prev = e.Hash
		next = e.Seq
	}
	return evs, next, prev, nil
}

// Verify 重算全量事件链，篡改/断裂即报错。
func Verify(path string) error {
	events, _, _, err := LoadEvents(path)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return fmt.Errorf("store: 审计链缺失或为空 %q", path)
	}
	return nil
}
