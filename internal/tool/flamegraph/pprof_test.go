package flamegraph

import (
	"bytes"
	"compress/gzip"
	"testing"
)

// ---- 手写 protobuf 编码助手（仅测试用）----

func pbVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			out = append(out, b)
			return out
		}
	}
}

func pbTag(field, wire int) []byte { return pbVarint(uint64(field<<3 | wire)) }

func pbBytes(field int, b []byte) []byte {
	out := pbTag(field, 2)
	out = append(out, pbVarint(uint64(len(b)))...)
	return append(out, b...)
}

func pbPackedUint64(field int, vals []uint64) []byte {
	var body []byte
	for _, v := range vals {
		body = append(body, pbVarint(v)...)
	}
	return pbBytes(field, body)
}

func pbPackedInt64(field int, vals []int64) []byte {
	var body []byte
	for _, v := range vals {
		body = append(body, pbVarint(uint64(v))...)
	}
	return pbBytes(field, body)
}

func pbStr(field int, s string) []byte { return pbBytes(field, []byte(s)) }

// buildSamplePprof 构造最小合法 profile：
// 栈（叶子优先 location 序）：leaf(fn_leaf) ← mid(fn_mid) ← root(fn_root)，样本数 7、值列 7000。
func buildSamplePprof(t *testing.T) []byte {
	t.Helper()
	var buf []byte
	// sample_type: 一个 ValueType{type:1("samples"), unit:2("count")}
	vt := append(pbTag(1, 0), pbVarint(1)...) // ValueType.type = 1
	vt = append(vt, pbTag(2, 0)...)
	vt = append(vt, pbVarint(2)...) // ValueType.unit = 2
	buf = append(buf, pbBytes(1, vt)...)
	// sample: location_id=[3,2,1]（叶子优先），value=[7,7000]
	sampleBody := append(pbPackedUint64(1, []uint64{3, 2, 1}), pbPackedInt64(2, []int64{7, 7000})...)
	buf = append(buf, pbBytes(2, sampleBody)...)
	// location 1/2/3：Location{id:i, line: Line{function_id:i}}
	for i := uint64(1); i <= 3; i++ {
		lineField := pbBytes(4, append(pbTag(1, 0), pbVarint(i)...)) // Line.function_id = i
		locBody := append(pbTag(1, 0), pbVarint(i)...)               // Location.id = i
		locBody = append(locBody, lineField...)
		buf = append(buf, pbBytes(4, locBody)...)
	}
	// function 1/2/3：name 是 string_table 下标的十进制串（pprof 惯例）3/4/5
	names := map[uint64]string{1: "3", 2: "4", 3: "5"}
	for i := uint64(1); i <= 3; i++ {
		fnBody := append(pbTag(1, 0), pbVarint(i)...) // Function.id = i
		fnBody = append(fnBody, pbStr(2, names[i])...)
		buf = append(buf, pbBytes(5, fnBody)...)
	}
	// string_table: idx0 必须是 ""
	for _, s := range []string{"", "samples", "count", "fn_root", "fn_mid", "fn_leaf"} {
		buf = append(buf, pbStr(6, s)...)
	}
	// 未知字段（field 7 varint）必须被跳过
	buf = append(buf, pbTag(7, 0)...)
	buf = append(buf, pbVarint(42)...)
	return buf
}

func TestDecodePprofGzip(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(buildSamplePprof(t)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	samples, units, err := DecodePprofGzip(gz.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if units != "samples/count" {
		t.Fatalf("units 不符: %q", units)
	}
	if len(samples) != 1 {
		t.Fatalf("应 1 条样本，实得 %d", len(samples))
	}
	// 叶子优先 → 输出翻转为根→叶
	want := []string{"fn_root", "fn_mid", "fn_leaf"}
	for i, f := range want {
		if samples[0].Frames[i] != f {
			t.Fatalf("栈帧序不符（应根→叶）: %v", samples[0].Frames)
		}
	}
	if samples[0].Count != 7 {
		t.Fatalf("应取 value[0]=7，实得 %d", samples[0].Count)
	}
}

func TestDecodePprofRaw(t *testing.T) {
	// 无 gzip 魔数 → 按原始 protobuf 解析
	samples, _, err := DecodePprofGzip(buildSamplePprof(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].Count != 7 {
		t.Fatalf("原始 protobuf 解析不符: %+v", samples)
	}
}

func TestDecodePprofErrors(t *testing.T) {
	raw := buildSamplePprof(t)
	// 截断
	if _, _, err := DecodePprofGzip(raw[:len(raw)-3]); err == nil {
		t.Fatal("截断输入必须显式报错")
	}
	// gzip 损坏
	if _, _, err := DecodePprofGzip([]byte{0x1f, 0x8b, 0x99}); err == nil {
		t.Fatal("损坏 gzip 必须显式报错")
	}
	// 空 profile（无 sample_type 无样本）
	if _, _, err := DecodePprofGzip(nil); err == nil {
		t.Fatal("空输入必须显式报错")
	}
	// function name 非下标串
	bad := replaceOnce(raw, pbStr(2, "3"), pbStr(2, "notanindex"))
	if _, _, err := DecodePprofGzip(bad); err == nil {
		t.Fatal("非法 name 下标必须显式报错")
	}
	// 样本引用未知 location
	bad2 := replaceOnce(raw, pbPackedUint64(1, []uint64{3, 2, 1}), pbPackedUint64(1, []uint64{9, 2, 1}))
	if _, _, err := DecodePprofGzip(bad2); err == nil {
		t.Fatal("未知 location 必须显式报错")
	}
}

// replaceOnce 替换字节串首次出现（测试辅助）。
func replaceOnce(b, old, repl []byte) []byte {
	idx := bytes.Index(b, old)
	if idx < 0 {
		return b
	}
	out := make([]byte, 0, len(b)-len(old)+len(repl))
	out = append(out, b[:idx]...)
	out = append(out, repl...)
	return append(out, b[idx+len(old):]...)
}

func TestPprofZeroValueSamplesFiltered(t *testing.T) {
	raw := buildSamplePprof(t)
	// 追加一条 0 值样本（location 同栈，value 0）→ 滤除，不影响结果
	zero := pbBytes(2, append(pbPackedUint64(1, []uint64{3, 2, 1}), pbPackedInt64(2, []int64{0, 0})...))
	raw = append(raw, zero...)
	samples, _, err := DecodePprofGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].Count != 7 {
		t.Fatalf("0 值样本应滤除: %+v", samples)
	}
}
