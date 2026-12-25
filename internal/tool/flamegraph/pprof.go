// pprof profile 最小子集解码器（纯 stdlib：compress/gzip + 手写 protobuf 遍历）。
//
// 依赖裁决（spec §6）：不引入 google/pprof（依赖树过重）——本解码器只覆盖
// 提栈所需字段：sample_type/sample/location/function/string_table，其余字段
// 按 wire type 跳过。两个 pprof 惯例必须处理：
//   - Function.name 字段内容是 string_table 下标的十进制字符串（不是原名）；
//   - Sample.location_id[0] 是叶子帧，输出须翻转为根→叶。
//
// 诚实边界：截断/未知 wire type/越界下标一律显式报错；0 值样本滤除
// （pprof 允许 0 值样本，聚合无信号）。字段覆盖面扩大是显式评审项。

package flamegraph

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"strconv"
)

// DecodePprofGzip 解析 gzip 压缩的 pprof protobuf；无 gzip 魔数时按原始
// protobuf 解析（容错，文档化行为）。返回样本（根→叶序）与单位串（如 "samples/count"）。
func DecodePprofGzip(data []byte) ([]Sample, string, error) {
	raw := data
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, "", errShort(fmt.Sprintf("gzip 解压失败: %v", err))
		}
		raw, err = io.ReadAll(zr)
		if err != nil {
			return nil, "", errShort(fmt.Sprintf("gzip 读取失败: %v", err))
		}
	}
	return decodePprof(raw)
}

// pprofFile 中间表示：解析期收全字段，解析后再解析名字（string_table 通常在文末）。
type pprofFile struct {
	strings     []string
	funcNameIdx map[uint64]int64  // function id → string_table 下标
	locFunc     map[uint64]uint64 // location id → 首个 function id
	samples     []ppSample
	typeIdx     int64 // sample_type[0].type
	unitIdx     int64 // sample_type[0].unit
	haveType    bool
}

type ppSample struct {
	locs []uint64
	vals []int64
}

func decodePprof(data []byte) ([]Sample, string, error) {
	p := &pprofFile{funcNameIdx: map[uint64]int64{}, locFunc: map[uint64]uint64{}, typeIdx: -1, unitIdx: -1}
	r := &pbReader{b: data}
	for r.remaining() > 0 {
		field, wire, err := r.tag()
		if err != nil {
			return nil, "", errShort(fmt.Sprintf("pprof 字段头截断: %v", err))
		}
		switch field {
		case 1: // sample_type（ValueType）——取第一个
			b, err := r.bytesField(wire)
			if err != nil {
				return nil, "", errShort(fmt.Sprintf("sample_type 解析失败: %v", err))
			}
			if !p.haveType {
				if t, u, err := parseValueType(b); err == nil {
					p.typeIdx, p.unitIdx, p.haveType = t, u, true
				}
			}
		case 2: // sample
			b, err := r.bytesField(wire)
			if err != nil {
				return nil, "", errShort(fmt.Sprintf("sample 解析失败: %v", err))
			}
			s, err := parseSample(b)
			if err != nil {
				return nil, "", err
			}
			p.samples = append(p.samples, s)
		case 4: // location
			b, err := r.bytesField(wire)
			if err != nil {
				return nil, "", errShort(fmt.Sprintf("location 解析失败: %v", err))
			}
			if err := parseLocation(b, p); err != nil {
				return nil, "", err
			}
		case 5: // function
			b, err := r.bytesField(wire)
			if err != nil {
				return nil, "", errShort(fmt.Sprintf("function 解析失败: %v", err))
			}
			if err := parseFunction(b, p); err != nil {
				return nil, "", err
			}
		case 6: // string_table（repeated string）
			b, err := r.bytesField(wire)
			if err != nil {
				return nil, "", errShort(fmt.Sprintf("string_table 解析失败: %v", err))
			}
			p.strings = append(p.strings, string(b))
		default:
			if err := r.skip(wire); err != nil {
				return nil, "", errShort(err.Error())
			}
		}
	}
	return p.resolve()
}

// resolve 把中间表示解析为样本（名字经 string_table），并做完整性校验。
func (p *pprofFile) resolve() ([]Sample, string, error) {
	if !p.haveType {
		return nil, "", errShort("pprof 缺 sample_type")
	}
	if !p.idxValid(p.typeIdx) || !p.idxValid(p.unitIdx) {
		return nil, "", errShort("sample_type 下标越界")
	}
	units := p.strings[p.typeIdx] + "/" + p.strings[p.unitIdx]
	if len(p.samples) == 0 {
		return nil, "", errShort("pprof 无样本")
	}
	var out []Sample
	for _, s := range p.samples {
		if len(s.vals) == 0 {
			return nil, "", errShort("样本缺 value 列")
		}
		count := s.vals[0] // 取第一列（Go pprof 第一列固定为样本数）
		if count <= 0 {
			continue // 0 值样本滤除（聚合无信号）
		}
		if len(s.locs) == 0 {
			return nil, "", errShort("样本缺位置")
		}
		frames := make([]string, 0, len(s.locs))
		for i := len(s.locs) - 1; i >= 0; i-- { // location_id[0] 是叶子 → 反转为根→叶
			fid, ok := p.locFunc[s.locs[i]]
			if !ok {
				return nil, "", errShort(fmt.Sprintf("样本引用未知位置 %d", s.locs[i]))
			}
			nidx, ok := p.funcNameIdx[fid]
			if !ok {
				return nil, "", errShort(fmt.Sprintf("位置引用未知函数 %d", fid))
			}
			if !p.idxValid(nidx) {
				return nil, "", errShort(fmt.Sprintf("函数名下标越界 %d", nidx))
			}
			frames = append(frames, p.strings[nidx])
		}
		out = append(out, Sample{Frames: frames, Count: count})
	}
	if len(out) == 0 {
		return nil, "", errShort("pprof 无有效样本（全为 0 值）")
	}
	return out, units, nil
}

func (p *pprofFile) idxValid(i int64) bool {
	return i >= 0 && i < int64(len(p.strings))
}

// parseValueType ValueType{1: type, 2: unit}（string_table 下标）。
func parseValueType(b []byte) (int64, int64, error) {
	r := &pbReader{b: b}
	var t, u int64 = -1, -1
	for r.remaining() > 0 {
		field, wire, err := r.tag()
		if err != nil {
			return 0, 0, err
		}
		switch field {
		case 1:
			v, err := r.varint()
			if err != nil {
				return 0, 0, err
			}
			t = int64(v)
		case 2:
			v, err := r.varint()
			if err != nil {
				return 0, 0, err
			}
			u = int64(v)
		default:
			if err := r.skip(wire); err != nil {
				return 0, 0, err
			}
		}
	}
	if t < 0 || u < 0 {
		return 0, 0, fmt.Errorf("ValueType 缺 type/unit")
	}
	return t, u, nil
}

// parseSample Sample{1: location_id(packed), 2: value(packed), 3: label——跳过}。
func parseSample(b []byte) (ppSample, error) {
	r := &pbReader{b: b}
	s := ppSample{}
	for r.remaining() > 0 {
		field, wire, err := r.tag()
		if err != nil {
			return s, errShort(fmt.Sprintf("sample 字段头截断: %v", err))
		}
		switch field {
		case 1:
			locs, err := r.packedUint64(wire)
			if err != nil {
				return s, errShort(fmt.Sprintf("location_id 解析失败: %v", err))
			}
			s.locs = append(s.locs, locs...)
		case 2:
			vals, err := r.packedInt64(wire)
			if err != nil {
				return s, errShort(fmt.Sprintf("value 解析失败: %v", err))
			}
			s.vals = append(s.vals, vals...)
		default:
			if err := r.skip(wire); err != nil {
				return s, errShort(err.Error())
			}
		}
	}
	return s, nil
}

// parseLocation Location{1: id, 4: Line{1: function_id}}——取首个 line 的函数。
func parseLocation(b []byte, p *pprofFile) error {
	r := &pbReader{b: b}
	var id uint64
	haveID := false
	for r.remaining() > 0 {
		field, wire, err := r.tag()
		if err != nil {
			return errShort(fmt.Sprintf("location 字段头截断: %v", err))
		}
		switch field {
		case 1:
			v, err := r.varint()
			if err != nil {
				return errShort(fmt.Sprintf("location id 解析失败: %v", err))
			}
			id, haveID = v, true
		case 4:
			lb, err := r.bytesField(wire)
			if err != nil {
				return errShort(fmt.Sprintf("line 解析失败: %v", err))
			}
			lr := &pbReader{b: lb}
			for lr.remaining() > 0 {
				lf, lw, err := lr.tag()
				if err != nil {
					return errShort(fmt.Sprintf("line 字段头截断: %v", err))
				}
				if lf == 1 && lw == 0 {
					fv, err := lr.varint()
					if err != nil {
						return errShort(fmt.Sprintf("function_id 解析失败: %v", err))
					}
					if _, dup := p.locFunc[id]; !dup {
						p.locFunc[id] = fv
					}
				} else if err := lr.skip(lw); err != nil {
					return errShort(err.Error())
				}
			}
		default:
			if err := r.skip(wire); err != nil {
				return errShort(err.Error())
			}
		}
	}
	if !haveID {
		return errShort("location 缺 id")
	}
	return nil
}

// parseFunction Function{1: id, 2: name（string_table 下标的十进制字符串）}。
func parseFunction(b []byte, p *pprofFile) error {
	r := &pbReader{b: b}
	var id uint64
	haveID := false
	for r.remaining() > 0 {
		field, wire, err := r.tag()
		if err != nil {
			return errShort(fmt.Sprintf("function 字段头截断: %v", err))
		}
		switch field {
		case 1:
			v, err := r.varint()
			if err != nil {
				return errShort(fmt.Sprintf("function id 解析失败: %v", err))
			}
			id, haveID = v, true
		case 2:
			nb, err := r.bytesField(wire)
			if err != nil {
				return errShort(fmt.Sprintf("function name 解析失败: %v", err))
			}
			idx, cerr := strconv.ParseInt(string(nb), 10, 64)
			if cerr != nil {
				return errShort(fmt.Sprintf("function name %q 非 string_table 下标（pprof 惯例）", string(nb)))
			}
			p.funcNameIdx[id] = idx
		default:
			if err := r.skip(wire); err != nil {
				return errShort(err.Error())
			}
		}
	}
	if !haveID {
		return errShort("function 缺 id")
	}
	return nil
}

// pbReader protobuf wire format 最小遍历器（varint/fixed64/bytes/fixed32）。
type pbReader struct {
	b   []byte
	pos int
}

func (r *pbReader) remaining() int { return len(r.b) - r.pos }

func (r *pbReader) varint() (uint64, error) {
	var v uint64
	shift := uint(0)
	for {
		if r.pos >= len(r.b) {
			return 0, fmt.Errorf("varint 截断")
		}
		c := r.b[r.pos]
		r.pos++
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, nil
		}
		shift += 7
		if shift >= 64 {
			return 0, fmt.Errorf("varint 溢出")
		}
	}
}

func (r *pbReader) tag() (field, wire int, err error) {
	v, err := r.varint()
	if err != nil {
		return 0, 0, err
	}
	return int(v >> 3), int(v & 7), nil
}

func (r *pbReader) bytesField(wire int) ([]byte, error) {
	if wire != 2 {
		return nil, fmt.Errorf("字段不是长度界定型（wire=%d）", wire)
	}
	n, err := r.varint()
	if err != nil {
		return nil, err
	}
	if r.remaining() < int(n) {
		return nil, fmt.Errorf("长度界定字段截断")
	}
	out := r.b[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return out, nil
}

// packedUint64 读取 packed repeated uint64（wire 2）或单值（wire 0）。
func (r *pbReader) packedUint64(wire int) ([]uint64, error) {
	if wire == 0 {
		v, err := r.varint()
		return []uint64{v}, err
	}
	b, err := r.bytesField(wire)
	if err != nil {
		return nil, err
	}
	sub := &pbReader{b: b}
	var out []uint64
	for sub.remaining() > 0 {
		v, err := sub.varint()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// packedInt64 读取 packed repeated int64（proto3 int64 varint，非 zigzag）。
func (r *pbReader) packedInt64(wire int) ([]int64, error) {
	raw, err := r.packedUint64(wire)
	if err != nil {
		return nil, err
	}
	out := make([]int64, len(raw))
	for i, v := range raw {
		out[i] = int64(v)
	}
	return out, nil
}

func (r *pbReader) skip(wire int) error {
	switch wire {
	case 0:
		if _, err := r.varint(); err != nil {
			return fmt.Errorf("跳过 varint: %v", err)
		}
	case 1:
		if r.remaining() < 8 {
			return fmt.Errorf("跳过 fixed64 截断")
		}
		r.pos += 8
	case 2:
		if _, err := r.bytesField(2); err != nil {
			return fmt.Errorf("跳过 bytes: %v", err)
		}
	case 5:
		if r.remaining() < 4 {
			return fmt.Errorf("跳过 fixed32 截断")
		}
		r.pos += 4
	default:
		return fmt.Errorf("不支持的 wire type %d（profile.proto 最小子集外）", wire)
	}
	return nil
}
