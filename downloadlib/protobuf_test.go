package downloadlib

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestProtobufRoundTrip(t *testing.T) {
	var e pbEncoder
	e.varintField(1, 0)
	e.varintField(2, 1)
	e.varintField(3, 127)
	e.varintField(4, 128)
	e.varintField(5, 300)
	e.varintField(6, 1<<63)
	e.varintField(7, ^uint64(0))
	e.int64Field(8, 1798741821)
	e.bytesField(9, []byte("hello"))
	e.stringField(10, "world")
	e.bytesField(11, nil) // present but empty

	fields, err := parseProto(e.buf)
	if err != nil {
		t.Fatalf("parseProto: %v", err)
	}
	if len(fields) != 11 {
		t.Fatalf("got %d fields, want 11", len(fields))
	}
	wantVarints := map[int]uint64{
		1: 0, 2: 1, 3: 127, 4: 128, 5: 300, 6: 1 << 63, 7: ^uint64(0), 8: 1798741821,
	}
	for num, want := range wantVarints {
		got, ok := firstVarint(fields, num)
		if !ok || got != want {
			t.Errorf("field %d = %d (ok=%v), want %d", num, got, ok, want)
		}
	}
	if got := string(firstBytes(fields, 9)); got != "hello" {
		t.Errorf("field 9 = %q, want hello", got)
	}
	if got := string(firstBytes(fields, 10)); got != "world" {
		t.Errorf("field 10 = %q, want world", got)
	}
	if b := firstBytes(fields, 11); b == nil || len(b) != 0 {
		t.Errorf("field 11 = %v, want present-but-empty", b)
	}
	if b := firstBytes(fields, 12); b != nil {
		t.Errorf("absent field 12 = %v, want nil", b)
	}
	if _, ok := firstVarint(fields, 12); ok {
		t.Error("absent varint field 12 should not be found")
	}
}

func TestProtobufKnownBytes(t *testing.T) {
	// Hand-computed wire encoding: field 1 varint 1 is 0x08 0x01; field 2
	// bytes "hi" is 0x12 0x02 'h' 'i'; field 3 varint 300 is 0x18 0xac 0x02.
	var e pbEncoder
	e.varintField(1, 1)
	e.bytesField(2, []byte("hi"))
	e.varintField(3, 300)
	want := "08011202686918ac02"
	if got := hex.EncodeToString(e.buf); got != want {
		t.Fatalf("encoded = %s, want %s", got, want)
	}

	// And decoding those exact bytes gives the same values back.
	raw, _ := hex.DecodeString(want)
	fields, err := parseProto(raw)
	if err != nil {
		t.Fatalf("parseProto: %v", err)
	}
	if v, _ := firstVarint(fields, 1); v != 1 {
		t.Errorf("field 1 = %d", v)
	}
	if string(firstBytes(fields, 2)) != "hi" {
		t.Errorf("field 2 = %q", firstBytes(fields, 2))
	}
	if v, _ := firstVarint(fields, 3); v != 300 {
		t.Errorf("field 3 = %d", v)
	}
}

func TestProtobufRepeatedAndNested(t *testing.T) {
	var inner pbEncoder
	inner.varintField(1, 7)
	inner.bytesField(2, []byte{0xde, 0xad, 0xbe, 0xef})

	var outer pbEncoder
	outer.bytesField(1, []byte("a"))
	outer.bytesField(1, []byte("b"))
	outer.bytesField(3, inner.buf)
	outer.bytesField(3, inner.buf)

	fields, err := parseProto(outer.buf)
	if err != nil {
		t.Fatalf("parseProto: %v", err)
	}
	got := allBytes(fields, 1)
	if len(got) != 2 || string(got[0]) != "a" || string(got[1]) != "b" {
		t.Errorf("repeated field 1 = %q", got)
	}
	nested := allBytes(fields, 3)
	if len(nested) != 2 || !bytes.Equal(nested[0], inner.buf) {
		t.Fatalf("repeated nested field 3 = %d entries", len(nested))
	}
	nf, err := parseProto(nested[0])
	if err != nil {
		t.Fatalf("parse nested: %v", err)
	}
	if v, _ := firstVarint(nf, 1); v != 7 {
		t.Errorf("nested field 1 = %d", v)
	}
	if !bytes.Equal(firstBytes(nf, 2), []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Errorf("nested field 2 = %x", firstBytes(nf, 2))
	}
}

func TestProtobufWireTypes(t *testing.T) {
	// fixed64 (wire 1) and fixed32 (wire 5) fields must be skipped cleanly.
	var e pbEncoder
	e.tag(1, wireFixed64)
	e.buf = append(e.buf, 1, 2, 3, 4, 5, 6, 7, 8)
	e.tag(2, wireFixed32)
	e.buf = append(e.buf, 9, 10, 11, 12)
	e.varintField(3, 42)
	fields, err := parseProto(e.buf)
	if err != nil {
		t.Fatalf("parseProto: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("got %d fields, want 3", len(fields))
	}
	if fields[0].Wire != wireFixed64 || fields[0].Fixed != 0x0807060504030201 {
		t.Errorf("fixed64 field = %+v", fields[0])
	}
	if fields[1].Wire != wireFixed32 || fields[1].Fixed != 0x0c0b0a09 {
		t.Errorf("fixed32 field = %+v", fields[1])
	}
	if v, _ := firstVarint(fields, 3); v != 42 {
		t.Errorf("field 3 = %d", v)
	}
}

func TestProtobufMalformed(t *testing.T) {
	cases := map[string][]byte{
		"truncated varint":      {0x08},
		"unterminated varint":   {0x08, 0x80},
		"varint overflow":       {0x08, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01},
		"field number zero":     {0x00, 0x01},
		"truncated length":      {0x12, 0x05, 'a', 'b'},
		"truncated fixed64":     {0x09, 0x01, 0x02, 0x03},
		"truncated fixed32":     {0x15, 0x01, 0x02},
		"unsupported wire type": {0x1b, 0x00}, // wire type 3 (start group)
		"length integer huge":   {0x12, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	}
	for name, data := range cases {
		if _, err := parseProto(data); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if fields, err := parseProto(nil); err != nil || len(fields) != 0 {
		t.Errorf("empty input = %v, %v; want no fields and no error", fields, err)
	}
}
