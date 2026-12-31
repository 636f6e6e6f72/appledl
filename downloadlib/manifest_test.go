package downloadlib

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Representative slice of Apple's multi-variant master playlist for a song.
const testMasterPlaylist = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-SESSION-DATA:DATA-ID="com.apple.hls.AudioSessionKeyInfo",VALUE="eyIxIjp7fX0="
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-stereo-256",AUTOSELECT=YES,CHANNELS="2",NAME="songEnhanced"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-44100-24",AUTOSELECT=YES,CHANNELS="2",NAME="songEnhanced",SAMPLE-RATE=44100,BIT-DEPTH=24

#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=257557,BANDWIDTH=264221,CODECS="mp4a.40.2",STABLE-VARIANT-ID="d4612e",AUDIO="audio-stereo-256-downmix"
P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=1611679,BANDWIDTH=1705937,CODECS="alac",STABLE-VARIANT-ID="b8c060",AUDIO="audio-alac-stereo-44100-24"
P1417620385_A1817609509_audio_en_gr2116_alac.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=130596,CODECS="mp4a.40.2",AUDIO="audio-stereo-128"
https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/absolute/gr128.m3u8

#EXT-X-SESSION-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,AAAAOHBzc2gAAAAA7e+LqXnWSs6jyCfc1R0h7QAAABgSEAAAAABUfyuhYzI0ICAgICBI88aJmwY=",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",KEYFORMATVERSIONS="1"
`

func TestParseMasterPlaylist(t *testing.T) {
	base := "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/73/85/62/abc/P1417620385_default.m3u8"
	m, err := ParseMasterPlaylist(base, []byte(testMasterPlaylist))
	if err != nil {
		t.Fatalf("ParseMasterPlaylist: %v", err)
	}
	if len(m.Variants) != 3 {
		t.Fatalf("got %d variants, want 3", len(m.Variants))
	}
	wantFirst := "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/73/85/62/abc/P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm.m3u8"
	if m.Variants[0].URL != wantFirst {
		t.Errorf("first variant URL = %q, want %q", m.Variants[0].URL, wantFirst)
	}
	if m.Variants[0].Bandwidth != 264221 || m.Variants[0].Codecs != "mp4a.40.2" || m.Variants[0].Audio != "audio-stereo-256-downmix" {
		t.Errorf("first variant attributes = %+v", m.Variants[0])
	}
	if m.Variants[1].URL != "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/73/85/62/abc/P1417620385_A1817609509_audio_en_gr2116_alac.m3u8" {
		t.Errorf("second variant URL = %q", m.Variants[1].URL)
	}
	// An absolute variant URI must survive untouched.
	if m.Variants[2].URL != "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/absolute/gr128.m3u8" {
		t.Errorf("absolute variant URL = %q", m.Variants[2].URL)
	}
	first, err := m.First()
	if err != nil || first.URL != wantFirst {
		t.Errorf("First() = %+v, %v", first, err)
	}

	empty, err := ParseMasterPlaylist(base, []byte("#EXTM3U\n#EXT-X-VERSION:7\n"))
	if err != nil {
		t.Fatalf("empty master: %v", err)
	}
	if _, err := empty.First(); err == nil {
		t.Error("First() on empty master should fail")
	}
}

func TestParseMasterPlaylistErrors(t *testing.T) {
	if _, err := ParseMasterPlaylist("https://x/y.m3u8", []byte("not a playlist")); err == nil {
		t.Error("missing #EXTM3U should fail")
	}
	if _, err := ParseMasterPlaylist("https://x/y.m3u8", []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"unterminated\n")); err == nil {
		t.Error("unterminated quote should fail")
	}
}

const testWidevinePSSHc24 = "AAAAOHBzc2gAAAAA7e+LqXnWSs6jyCfc1R0h7QAAABgSEAAAAABUfyuhYzI0ICAgICBI88aJmwY="
const testWidevinePSSHs1e1 = "AAAAOHBzc2gAAAAA7e+LqXnWSs6jyCfc1R0h7QAAABgSEAAAAAAAAAAAczEvZTEgICBI88aJmwY="
const testPlayReadyKey = "data:text/plain;charset=UTF-16;base64,dgEAAAEAAQC0ATwAVwBSAE0ASABFAEEARABFAFIA"

// Media playlist shaped like Apple's current 256k variant: the init segment
// and first media segment use the "s1/e1" sample-key placeholder, the real
// key (c24) starts at the second segment, and every segment is a byte range
// of one resource.
const testMediaPlaylist = `#EXTM3U
#EXT-X-TARGETDURATION:15
#EXT-X-VERSION:7
#EXT-X-MEDIA-SEQUENCE:0
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://itunes.apple.com/P000000000/s1/e1",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + testPlayReadyKey + `",KEYFORMAT="com.microsoft.playready",KEYFORMATVERSIONS="1"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,` + testWidevinePSSHs1e1 + `",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",KEYFORMATVERSIONS="1"
#EXT-X-MAP:URI="P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4",BYTERANGE="1124@0"
#EXTINF:14.99733,
#EXT-X-BYTERANGE:477774@1124
P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://itunes.apple.com/p1417620385/c24",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + testPlayReadyKey + `",KEYFORMAT="com.microsoft.playready",KEYFORMATVERSIONS="1"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,` + testWidevinePSSHc24 + `",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",KEYFORMATVERSIONS="1"
#EXTINF:14.99733,
#EXT-X-BYTERANGE:473877@478898
P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4
#EXTINF:14.99733,
#EXT-X-BYTERANGE:482754
P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4
#EXTINF:4.07600,
#EXT-X-BYTERANGE:129537@5796021
P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4
#EXT-X-ENDLIST
`

func TestParseMediaPlaylistByteRanges(t *testing.T) {
	base := "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/73/85/62/abc/P1417620385_default.m3u8"
	p, err := ParseMediaPlaylist(base, []byte(testMediaPlaylist))
	if err != nil {
		t.Fatalf("ParseMediaPlaylist: %v", err)
	}
	const resource = "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/73/85/62/abc/P1417620385_A1817609509_audio_en_gr256_mp4a-40-2_dm_m.mp4"

	if p.Init == nil {
		t.Fatal("init segment missing")
	}
	if p.Init.URL != resource {
		t.Errorf("init URL = %q", p.Init.URL)
	}
	if p.Init.Range == nil || p.Init.Range.Offset != 0 || p.Init.Range.Length != 1124 {
		t.Errorf("init range = %+v, want 0+1124", p.Init.Range)
	}

	want := []ByteRange{
		{Offset: 1124, Length: 477774},
		{Offset: 478898, Length: 473877},
		// No explicit offset: continues where the previous sub-range ended.
		{Offset: 478898 + 473877, Length: 482754},
		{Offset: 5796021, Length: 129537},
	}
	if len(p.Segments) != len(want) {
		t.Fatalf("got %d segments, want %d", len(p.Segments), len(want))
	}
	for i, w := range want {
		s := p.Segments[i]
		if s.URL != resource {
			t.Errorf("segment %d URL = %q", i, s.URL)
		}
		if s.Range == nil || *s.Range != w {
			t.Errorf("segment %d range = %+v, want %+v", i, s.Range, w)
		}
	}
	if !p.EndList {
		t.Error("EndList = false, want true")
	}
	if len(p.Keys) != 6 {
		t.Errorf("got %d keys, want 6", len(p.Keys))
	}
	if p.Keys[0].KeyFormat != "com.apple.streamingkeydelivery" || p.Keys[0].Method != "SAMPLE-AES" ||
		p.Keys[0].URI != "skd://itunes.apple.com/P000000000/s1/e1" {
		t.Errorf("key[0] = %+v", p.Keys[0])
	}

	wv, err := p.Widevine()
	if err != nil {
		t.Fatalf("Widevine: %v", err)
	}
	if wv == nil {
		t.Fatal("Widevine returned nil for an encrypted playlist")
	}
	wantKID := "00000000547f2ba16332342020202020" // real key "c24     ", not the s1/e1 placeholder
	if got := strings.ToLower(hexString(wv.KeyID[:])); got != wantKID {
		t.Errorf("key id = %s, want %s", got, wantKID)
	}
	wantPSSH, _ := base64.StdEncoding.DecodeString(testWidevinePSSHc24)
	if string(wv.PSSH) != string(wantPSSH) {
		t.Errorf("PSSH = %x, want %x", wv.PSSH, wantPSSH)
	}
	if wv.URI != "data:;base64,"+testWidevinePSSHc24 {
		t.Errorf("URI = %q", wv.URI)
	}
	// The WidevinePsshData blob wraps the key id in field 2.
	if len(wv.Data) != 24 || wv.Data[0] != 0x12 || wv.Data[1] != 0x10 || string(wv.Data[2:18]) != string(wv.KeyID[:]) {
		t.Errorf("PSSH data blob = %x", wv.Data)
	}
}

// A playlist with no placeholder block (only the real Widevine key) and
// segment URLs rather than byte ranges, including a query string with commas.
const testMediaPlaylistPlain = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,` + testWidevinePSSHc24 + `",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",KEYFORMATVERSIONS="1"
#EXT-X-MAP:URI="init.mp4"
#EXTINF:10.0,
seg-1.m4s?x=1,2
#EXTINF:10.0,
/abs/seg-2.m4s
#EXTINF:10.0,
https://cdn.example/seg-3.m4s
#EXT-X-ENDLIST
`

func TestParseMediaPlaylistPlainSegments(t *testing.T) {
	base := "https://aod.itunes.apple.com/itunes-assets/x/y.m3u8?token=abc"
	p, err := ParseMediaPlaylist(base, []byte(testMediaPlaylistPlain))
	if err != nil {
		t.Fatalf("ParseMediaPlaylist: %v", err)
	}
	if p.Init == nil || p.Init.URL != "https://aod.itunes.apple.com/itunes-assets/x/init.mp4" || p.Init.Range != nil {
		t.Errorf("init = %+v, want whole init.mp4", p.Init)
	}
	wantURLs := []string{
		"https://aod.itunes.apple.com/itunes-assets/x/seg-1.m4s?x=1,2",
		"https://aod.itunes.apple.com/abs/seg-2.m4s",
		"https://cdn.example/seg-3.m4s",
	}
	if len(p.Segments) != len(wantURLs) {
		t.Fatalf("got %d segments, want %d", len(p.Segments), len(wantURLs))
	}
	for i, w := range wantURLs {
		if p.Segments[i].URL != w {
			t.Errorf("segment %d URL = %q, want %q", i, p.Segments[i].URL, w)
		}
		if p.Segments[i].Range != nil {
			t.Errorf("segment %d has unexpected range %+v", i, p.Segments[i].Range)
		}
	}
	wv, err := p.Widevine()
	if err != nil || wv == nil {
		t.Fatalf("Widevine = %v, %v", wv, err)
	}
	if string(wv.KeyID[:]) != string([]byte{0, 0, 0, 0, 0x54, 0x7f, 0x2b, 0xa1, 'c', '2', '4', ' ', ' ', ' ', ' ', ' '}) {
		t.Errorf("key id = %x", wv.KeyID)
	}
}

func TestMediaPlaylistPlaceholderOnly(t *testing.T) {
	// When only the placeholder key is present it is still returned.
	data := "#EXTM3U\n" +
		`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,` + testWidevinePSSHs1e1 + `",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"` + "\n" +
		"#EXTINF:1,\nseg.m4s\n"
	p, err := ParseMediaPlaylist("https://x/y.m3u8", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	wv, err := p.Widevine()
	if err != nil || wv == nil {
		t.Fatalf("Widevine = %v, %v", wv, err)
	}
	if wv.KeyID != placeholderKeyID {
		t.Errorf("key id = %x, want placeholder", wv.KeyID)
	}
}

func TestMediaPlaylistNoWidevine(t *testing.T) {
	data := "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/p1/c24\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n#EXTINF:1,\nseg.m4s\n"
	p, err := ParseMediaPlaylist("https://x/y.m3u8", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	wv, err := p.Widevine()
	if err != nil || wv != nil {
		t.Fatalf("Widevine = %v, %v; want nil, nil", wv, err)
	}
}

func TestParseMediaPlaylistErrors(t *testing.T) {
	cases := map[string]string{
		"no header":        "#EXT-X-VERSION:7\nseg.m4s\n",
		"no segments":      "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-ENDLIST\n",
		"bad byte range":   "#EXTM3U\n#EXT-X-BYTERANGE:abc\nseg.m4s\n",
		"zero byte range":  "#EXTM3U\n#EXT-X-BYTERANGE:0@0\nseg.m4s\n",
		"bad range offset": "#EXTM3U\n#EXT-X-BYTERANGE:10@x\nseg.m4s\n",
		"map without uri":  "#EXTM3U\n#EXT-X-MAP:BYTERANGE=\"10@0\"\n#EXTINF:1,\nseg.m4s\n",
	}
	for name, data := range cases {
		if _, err := ParseMediaPlaylist("https://x/y.m3u8", []byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseAttributes(t *testing.T) {
	attrs, err := parseAttributes(`METHOD=SAMPLE-AES,URI="data:text/plain;base64,AAAA,BBBB==",KEYFORMAT="urn:uuid:x",IV=0x00112233445566778899aabbccddeeff`)
	if err != nil {
		t.Fatalf("parseAttributes: %v", err)
	}
	if attrs["METHOD"] != "SAMPLE-AES" || attrs["URI"] != "data:text/plain;base64,AAAA,BBBB==" ||
		attrs["KEYFORMAT"] != "urn:uuid:x" || attrs["IV"] != "0x00112233445566778899aabbccddeeff" {
		t.Errorf("attrs = %v", attrs)
	}
	if _, err := parseAttributes(`URI="unterminated`); err == nil {
		t.Error("unterminated quote should fail")
	}
	if _, err := parseAttributes(`JUSTAKEY`); err == nil {
		t.Error("attribute without '=' should fail")
	}
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, c := range b {
		out[i*2] = digits[c>>4]
		out[i*2+1] = digits[c&0xf]
	}
	return string(out)
}
