package downloadlib

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Minimal protobuf wire-format codec. Apple's endpoints and the Widevine
// license protocol only need varints and length-delimited fields, so the
// package carries its own encoder/decoder instead of depending on a protobuf
// runtime.

const (
	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
	wireFixed32 = 5
)

type pbEncoder struct {
	buf []byte
}

func (e *pbEncoder) varint(v uint64) {
	for v >= 0x80 {
		e.buf = append(e.buf, byte(v&0x7f)|0x80)
		v >>= 7
	}
	e.buf = append(e.buf, byte(v))
}

func (e *pbEncoder) tag(field, wire int) {
	e.varint(uint64(field)<<3 | uint64(wire))
}

// varintField encodes a varint field (wire type 0).
func (e *pbEncoder) varintField(field int, v uint64) {
	e.tag(field, wireVarint)
	e.varint(v)
}

// int64Field encodes a signed 64-bit value as a two's-complement varint.
func (e *pbEncoder) int64Field(field int, v int64) {
	e.tag(field, wireVarint)
	e.varint(uint64(v))
}

// bytesField encodes a length-delimited field (wire type 2). Raw bytes,
// strings and nested messages all share this encoding.
func (e *pbEncoder) bytesField(field int, b []byte) {
	e.tag(field, wireBytes)
	e.varint(uint64(len(b)))
	e.buf = append(e.buf, b...)
}

func (e *pbEncoder) stringField(field int, s string) {
	e.bytesField(field, []byte(s))
}

// pbField is one decoded wire field. Only the member matching Wire is set.
type pbField struct {
	Num    int
	Wire   int
	Varint uint64
	Bytes  []byte
	Fixed  uint64
}

var errBadProto = errors.New("malformed protobuf")

func readVarint(b []byte, i int) (uint64, int, error) {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if i >= len(b) {
			return 0, i, fmt.Errorf("%w: truncated varint", errBadProto)
		}
		c := b[i]
		i++
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, i, nil
		}
	}
	return 0, i, fmt.Errorf("%w: varint overflows 64 bits", errBadProto)
}

// parseProto decodes a message into its fields in wire order. Unknown fields
// are preserved so callers can ignore fields they do not use.
func parseProto(b []byte) ([]pbField, error) {
	var fields []pbField
	i := 0
	for i < len(b) {
		tag, n, err := readVarint(b, i)
		if err != nil {
			return nil, err
		}
		i = n
		num := int(tag >> 3)
		wire := int(tag & 7)
		if num <= 0 {
			return nil, fmt.Errorf("%w: field number 0", errBadProto)
		}
		f := pbField{Num: num, Wire: wire}
		switch wire {
		case wireVarint:
			v, n, err := readVarint(b, i)
			if err != nil {
				return nil, err
			}
			f.Varint, i = v, n
		case wireFixed64:
			if len(b)-i < 8 {
				return nil, fmt.Errorf("%w: truncated fixed64 field %d", errBadProto, num)
			}
			f.Fixed = binary.LittleEndian.Uint64(b[i : i+8])
			i += 8
		case wireBytes:
			l, n, err := readVarint(b, i)
			if err != nil {
				return nil, err
			}
			i = n
			if l > uint64(len(b)-i) {
				return nil, fmt.Errorf("%w: field %d claims %d bytes, %d remain", errBadProto, num, l, len(b)-i)
			}
			f.Bytes = b[i : i+int(l)]
			i += int(l)
		case wireFixed32:
			if len(b)-i < 4 {
				return nil, fmt.Errorf("%w: truncated fixed32 field %d", errBadProto, num)
			}
			f.Fixed = uint64(binary.LittleEndian.Uint32(b[i : i+4]))
			i += 4
		default:
			return nil, fmt.Errorf("%w: field %d has unsupported wire type %d", errBadProto, num, wire)
		}
		fields = append(fields, f)
	}
	return fields, nil
}

// firstBytes returns the payload of the first length-delimited field num.
func firstBytes(fields []pbField, num int) []byte {
	for _, f := range fields {
		if f.Num == num && f.Wire == wireBytes {
			return f.Bytes
		}
	}
	return nil
}

// allBytes returns the payloads of every length-delimited field num.
func allBytes(fields []pbField, num int) [][]byte {
	var out [][]byte
	for _, f := range fields {
		if f.Num == num && f.Wire == wireBytes {
			out = append(out, f.Bytes)
		}
	}
	return out
}

// firstVarint returns the value of the first varint field num.
func firstVarint(fields []pbField, num int) (uint64, bool) {
	for _, f := range fields {
		if f.Num == num && f.Wire == wireVarint {
			return f.Varint, true
		}
	}
	return 0, false
}
