package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func at(i int) time.Time { return time.Date(2026, 12, 1, 10, 0, i, 0, time.UTC) }

// 架构不变量⑫：事件哈希链完整可验证，篡改必检出。
func TestEventChainVerifyAndTamper(t *testing.T) {
	dir := t.TempDir()
	st := &JSONLStore{Dir: dir}
	for i, kind := range []EventKind{EventRunStart, EventGateDeny, EventRunEnd} {
		if err := st.AppendEvent(at(i), Event{RunID: "r1", Kind: kind, Note: "n"}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "r1.events.jsonl")
	if err := Verify(path); err != nil {
		t.Fatalf("干净链不应报错: %v", err)
	}

	// 篡改 Note → 哈希链断裂
	data, _ := os.ReadFile(path)
	tampered := replaceAll(string(data), `"note":"n"`, `"note":"evil"`)
	_ = os.WriteFile(path, []byte(tampered), 0o644)
	if err := Verify(path); err == nil {
		t.Fatal("篡改必须被检出")
	}
}

// 链断裂（跳 Seq）必须被检出。
func TestEventChainSeqBreak(t *testing.T) {
	dir := t.TempDir()
	st := &JSONLStore{Dir: dir}
	_ = st.AppendEvent(at(0), Event{RunID: "r2", Kind: EventRunStart})
	_ = st.AppendEvent(at(1), Event{RunID: "r2", Kind: EventRunEnd})
	path := filepath.Join(dir, "r2.events.jsonl")
	data, _ := os.ReadFile(path)

	// 删掉第一行 → Seq 从 2 开始
	lines := splitLines(string(data))
	_ = os.WriteFile(path, []byte(lines[1]), 0o644)
	if err := Verify(path); err == nil {
		t.Fatal("Seq 断裂必须被检出")
	}
}

func replaceAll(s, old, replacement string) string {
	out := ""
	for {
		pos := indexOf(s, old)
		if pos < 0 {
			return out + s
		}
		out += s[:pos] + replacement
		s = s[pos+len(old):]
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, c := range s {
		if c == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(c)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func TestVerifyRequiresEvents(t *testing.T) {
	s := JSONLStore{Dir: t.TempDir()}
	path := s.EventPath("first")
	if Verify(path) == nil {
		t.Fatal("missing chain accepted")
	}
	if err := s.AppendEvent(at(0), Event{RunID: "first", Kind: EventRunStart}); err != nil {
		t.Fatal(err)
	}
	if err := Verify(path); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "\n", "{"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if Verify(path) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
