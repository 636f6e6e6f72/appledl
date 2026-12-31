package downloadlib

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestParseInitSegmentRealFixture(t *testing.T) {
	// The first 1124 bytes (ftyp+moov) of Apple's enhanced-HLS 256k variant
	// for a song: two identical 'enca' cbcs descriptions.
	data, err := os.ReadFile(filepath.Join("testdata", "init_256_dm.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	init, err := parseInitSegment(data)
	if err != nil {
		t.Fatalf("parseInitSegment: %v", err)
	}
	if init.TrackID != 1 || init.DefaultDesc != 1 {
		t.Errorf("TrackID=%d DefaultDesc=%d, want 1/1", init.TrackID, init.DefaultDesc)
	}
	if len(init.Descriptions) != 2 {
		t.Fatalf("got %d descriptions, want 2", len(init.Descriptions))
	}
	iv1 := []byte{0x01, 0xfd, 0x9a, 0x7b, 0x55, 0xfb, 0x70, 0x21, 0xec, 0x2a, 0x74, 0x21, 0xe3, 0x8a, 0x21, 0xf7}
	iv2 := []byte{0x07, 0xaf, 0x36, 0x88, 0x55, 0x3a, 0xef, 0xb2, 0x51, 0xa0, 0x87, 0x30, 0x1f, 0xc2, 0xa3, 0xf5}
	for i, d := range init.Descriptions {
		if d.Scheme != "cbcs" || !d.Protected || d.PerSampleIV != 0 {
			t.Errorf("description %d = %+v, want protected cbcs with constant IV", i+1, d)
		}
		if d.KID != ([16]byte{}) {
			t.Errorf("description %d KID = %x, want all zeros", i+1, d.KID)
		}
	}
	if !bytes.Equal(init.Descriptions[0].ConstantIV, iv1) || !bytes.Equal(init.Descriptions[1].ConstantIV, iv2) {
		t.Errorf("constant IVs = %x / %x", init.Descriptions[0].ConstantIV, init.Descriptions[1].ConstantIV)
	}
	if !init.usesPrefetchKey() {
		t.Error("usesPrefetchKey = false, want true for Apple's enhanced-HLS layout")
	}

	// Not an init segment.
	if _, err := parseInitSegment([]byte("garbage!")); err == nil {
		t.Error("garbage init segment should fail")
	}
	// Truncated moov.
	if _, err := parseInitSegment(data[:200]); err == nil {
		t.Error("truncated init segment should fail")
	}
}

func TestUsesPrefetchKey(t *testing.T) {
	cbcs := mp4SampleDesc{Scheme: "cbcs", Protected: true, ConstantIV: make([]byte, 16)}
	cases := []struct {
		name string
		m    mp4Init
		want bool
	}{
		{"two cbcs descriptions", mp4Init{Descriptions: []mp4SampleDesc{cbcs, cbcs}}, true},
		{"one description", mp4Init{Descriptions: []mp4SampleDesc{cbcs}}, false},
		{"three descriptions", mp4Init{Descriptions: []mp4SampleDesc{cbcs, cbcs, cbcs}}, false},
		{"second is cenc", mp4Init{Descriptions: []mp4SampleDesc{cbcs, {Scheme: "cenc", Protected: true}}}, false},
		{"first unprotected", mp4Init{Descriptions: []mp4SampleDesc{{Scheme: "cbcs"}, cbcs}}, false},
		{"per-sample IV", mp4Init{Descriptions: []mp4SampleDesc{{Scheme: "cbcs", Protected: true, PerSampleIV: 8, ConstantIV: make([]byte, 16)}, cbcs}}, false},
		{"no constant IV", mp4Init{Descriptions: []mp4SampleDesc{{Scheme: "cbcs", Protected: true}, cbcs}}, false},
	}
	for _, tc := range cases {
		if got := tc.m.usesPrefetchKey(); got != tc.want {
			t.Errorf("%s: usesPrefetchKey = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// --- synthetic fMP4 builder ------------------------------------------------

func makeTenc(version byte, iv []byte) []byte {
	body := []byte{version, 0, 0, 0, 0, 0, 1, 0} // fullbox, reserved, crypt/skip, isProtected=1, perSampleIV=0
	body = append(body, make([]byte, 16)...)     // KID zeros
	if version == 0 {
		// v0 has one reserved byte in place of the crypt/skip byte.
		body = append([]byte{version, 0, 0, 0, 0, 0, 1, 0}, make([]byte, 16)...)
	}
	body = append(body, byte(len(iv)))
	body = append(body, iv...)
	return box("tenc", body)
}

func makeEnca(version byte, iv []byte) []byte {
	schm := box("schm", []byte{0, 0, 0, 0, 'c', 'b', 'c', 's', 0, 1, 0, 0})
	schi := box("schi", makeTenc(version, iv))
	sinf := box("sinf", append(append(box("frma", []byte("mp4a")), schm...), schi...))
	payload := make([]byte, 28) // SampleEntry + AudioSampleEntry fields
	payload = append(payload, sinf...)
	return box("enca", payload)
}

func makeInitSegment(descs ...[]byte) []byte {
	stsdBody := make([]byte, 8)
	stsdBody[7] = byte(len(descs))
	for _, d := range descs {
		stsdBody = append(stsdBody, d...)
	}
	stbl := box("stbl", box("stsd", stsdBody))
	mdia := box("mdia", box("minf", stbl))
	trak := box("trak", append(buildTkhd(0, 1), mdia...))
	trex := box("trex", []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	moov := box("moov", append(trak, box("mvex", trex)...))
	return append(box("ftyp", []byte("M4A \x00\x00\x00\x00M4A ")), moov...)
}

// cbcEncrypt encrypts the full 16-byte blocks of sample with AES-CBC from iv;
// a trailing partial block is left as plaintext, like Apple's cbcs audio.
func cbcEncrypt(t *testing.T, key, iv, plain []byte) []byte {
	t.Helper()
	out := append([]byte(nil), plain...)
	n := len(out) / aes.BlockSize * aes.BlockSize
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out[:n], plain[:n])
	return out
}

func cbcDecrypt(t *testing.T, key, iv, ct []byte) []byte {
	t.Helper()
	out := append([]byte(nil), ct...)
	n := len(out) / aes.BlockSize * aes.BlockSize
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out[:n], out[:n])
	return out
}

// makeFragment builds a moof+mdat pair. descIndex 0 means "omit from tfhd"
// (use the trex default); sample sizes are stored per sample in the trun.
func makeFragment(descIndex uint32, mdatPayload []byte, sizes []uint32) []byte {
	tfhdFlags := uint32(0x020000) // default-base-is-moof
	if descIndex != 0 {
		tfhdFlags |= 0x2
	}
	tfhdBody := make([]byte, 8)
	binary.BigEndian.PutUint32(tfhdBody[0:4], tfhdFlags)
	binary.BigEndian.PutUint32(tfhdBody[4:8], 1) // track id
	if descIndex != 0 {
		tfhdBody = binary.BigEndian.AppendUint32(tfhdBody, descIndex)
	}
	trunBody := make([]byte, 12)                        // fullbox, sample_count, data_offset
	binary.BigEndian.PutUint32(trunBody[0:4], 0x000201) // data-offset + sample-size
	binary.BigEndian.PutUint32(trunBody[4:8], uint32(len(sizes)))
	for _, sz := range sizes {
		trunBody = binary.BigEndian.AppendUint32(trunBody, sz)
	}
	mfhd := box("mfhd", []byte{0, 0, 0, 0, 0, 0, 0, 1})
	tfhd := box("tfhd", tfhdBody)
	// The trun length does not depend on the data_offset value, so build the
	// fragment once to learn its size, then patch the offset and rebuild.
	build := func() []byte {
		traf := box("traf", append(append([]byte{}, tfhd...), box("trun", trunBody)...))
		return box("moof", append(append([]byte{}, mfhd...), traf...))
	}
	moofSize := len(build())
	binary.BigEndian.PutUint32(trunBody[8:12], uint32(moofSize+8)) // data starts after the mdat header
	moof := build()
	if len(moof) != moofSize {
		panic("moof size changed while patching data_offset")
	}
	return append(moof, box("mdat", mdatPayload)...)
}

func TestRekeyPrefetchFragments(t *testing.T) {
	iv1 := bytes.Repeat([]byte{0x11}, 16)
	iv2 := bytes.Repeat([]byte{0x22}, 16)
	contentKey := bytes.Repeat([]byte{0x5c}, 16)

	// Samples: one shorter than a block, one block and a 5-byte tail, and one
	// exact multiple of the block size.
	plain := [][]byte{
		bytes.Repeat([]byte{0xa1}, 10),
		bytes.Repeat([]byte{0xb2}, 37),
		bytes.Repeat([]byte{0xc3}, 48),
	}
	var encPrefetch, encLicensed []byte
	var sizes []uint32
	for _, p := range plain {
		q := cbcEncrypt(t, prefetchKey, iv1, p)
		encPrefetch = append(encPrefetch, q...)
		sizes = append(sizes, uint32(len(q)))
	}
	// A second fragment already encrypted with the licensed key (desc 2).
	plain2 := [][]byte{bytes.Repeat([]byte{0xd4}, 33), bytes.Repeat([]byte{0xe5}, 16)}
	var sizes2 []uint32
	for _, p := range plain2 {
		q := cbcEncrypt(t, contentKey, iv2, p)
		encLicensed = append(encLicensed, q...)
		sizes2 = append(sizes2, uint32(len(q)))
	}

	file := append([]byte{}, makeInitSegment(makeEnca(1, iv1), makeEnca(1, iv2))...)
	file = append(file, makeFragment(0, encPrefetch, sizes)...) // desc from trex default = 1
	file = append(file, makeFragment(2, encLicensed, sizes2)...)

	path := filepath.Join(t.TempDir(), "joined.m4a")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}

	init, err := parseInitSegment(file)
	if err != nil {
		t.Fatalf("parseInitSegment: %v", err)
	}
	if !init.usesPrefetchKey() {
		t.Fatalf("usesPrefetchKey = false; init = %+v", init)
	}
	n, err := rekeyPrefetchFragments(path, init, contentKey)
	if err != nil {
		t.Fatalf("rekeyPrefetchFragments: %v", err)
	}
	if n != len(plain) {
		t.Fatalf("re-keyed %d samples, want %d (description-2 fragment must be untouched)", n, len(plain))
	}

	// Read the rewritten file back and check every sample decrypts to its
	// plaintext with the licensed key and its own description's IV.
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(file) {
		t.Fatalf("re-keying changed the file size: %d -> %d", len(file), len(got))
	}
	moof1 := findBox(t, got, "moof", len(makeInitSegment(makeEnca(1, iv1), makeEnca(1, iv2))))
	moofSize := int(binary.BigEndian.Uint32(got[moof1 : moof1+4]))
	mdatPayload := moof1 + moofSize + 8
	pos := mdatPayload
	for i, p := range plain {
		q := got[pos : pos+len(p)]
		if dec := cbcDecrypt(t, contentKey, iv1, q); !bytes.Equal(dec, p) {
			t.Errorf("fragment 1 sample %d does not decrypt with the licensed key + IV1", i)
		}
		if bytes.Equal(q, cbcEncrypt(t, prefetchKey, iv1, p)) && len(p) >= 16 {
			t.Errorf("fragment 1 sample %d is still encrypted with the prefetch key", i)
		}
		pos += len(p)
	}
	moof2 := pos // the second moof follows the first mdat
	moof2Size := int(binary.BigEndian.Uint32(got[moof2 : moof2+4]))
	pos = moof2 + moof2Size + 8
	for i, p := range plain2 {
		q := got[pos : pos+len(p)]
		if !bytes.Equal(q, cbcEncrypt(t, contentKey, iv2, p)) {
			t.Errorf("fragment 2 sample %d was modified", i)
		}
		pos += len(p)
	}

	// Running again is harmless and only touches description-1 samples.
	if n2, err := rekeyPrefetchFragments(path, init, contentKey); err != nil || n2 != len(plain) {
		t.Errorf("second re-key = %d, %v", n2, err)
	}
}

func TestRekeyPrefetchNoPrefetchFragments(t *testing.T) {
	iv1 := bytes.Repeat([]byte{0x11}, 16)
	iv2 := bytes.Repeat([]byte{0x22}, 16)
	contentKey := bytes.Repeat([]byte{0x5c}, 16)
	file := append([]byte{}, makeInitSegment(makeEnca(1, iv1), makeEnca(1, iv2))...)
	file = append(file, makeFragment(2, bytes.Repeat([]byte{0x01}, 32), []uint32{32})...)
	path := filepath.Join(t.TempDir(), "joined.m4a")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	init, err := parseInitSegment(file)
	if err != nil {
		t.Fatal(err)
	}
	n, err := rekeyPrefetchFragments(path, init, contentKey)
	if err != nil || n != 0 {
		t.Errorf("re-keyed %d samples, err %v; want 0, nil", n, err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, file) {
		t.Error("file without description-1 fragments was modified")
	}
}

func TestCBCSRekeySampleRoundTrip(t *testing.T) {
	iv := bytes.Repeat([]byte{0x33}, 16)
	oldKey := prefetchKey
	newKey := bytes.Repeat([]byte{0x77}, 16)
	for _, n := range []int{0, 1, 15, 16, 17, 31, 32, 33, 100} {
		plain := make([]byte, n)
		for i := range plain {
			plain[i] = byte(i*7 + 3)
		}
		ct := cbcEncrypt(t, oldKey, iv, plain)
		rekeyed := append([]byte(nil), ct...)
		if err := cbcsRekeySample(rekeyed, oldKey, newKey, iv); err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if n < 16 {
			if !bytes.Equal(rekeyed, plain) {
				t.Errorf("n=%d: a single partial block must stay plaintext", n)
			}
		}
		if got := cbcDecrypt(t, newKey, iv, rekeyed); !bytes.Equal(got, plain) {
			t.Errorf("n=%d: decrypting re-keyed sample with the new key did not give the plaintext", n)
		}
		if n >= 16 && bytes.Equal(rekeyed, ct) {
			t.Errorf("n=%d: re-keyed sample is unchanged", n)
		}
		if n%16 != 0 && len(rekeyed) >= 16 {
			if !bytes.Equal(rekeyed[len(rekeyed)-n%16:], plain[len(plain)-n%16:]) {
				t.Errorf("n=%d: plaintext tail was modified", n)
			}
		}
	}
}

func findBox(t *testing.T, b []byte, typ string, from int) int {
	t.Helper()
	pos := from
	for pos+8 <= len(b) {
		size := int(binary.BigEndian.Uint32(b[pos : pos+4]))
		if string(b[pos+4:pos+8]) == typ {
			return pos
		}
		if size < 8 {
			break
		}
		pos += size
	}
	t.Fatalf("box %q not found at or after %d", typ, from)
	return -1
}
