package downloadlib

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testDevice(t *testing.T) *Device {
	t.Helper()
	dev, err := LoadDevice(filepath.Join("testdata", "default.wvd"))
	if err != nil {
		t.Fatalf("LoadDevice: %v", err)
	}
	return dev
}

func TestParsePSSHBox(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(testWidevinePSSHc24)
	if err != nil {
		t.Fatal(err)
	}
	info, err := ParsePSSH(raw)
	if err != nil {
		t.Fatalf("ParsePSSH: %v", err)
	}
	if !info.Box {
		t.Error("Box = false, want true")
	}
	if info.SystemID != widevineSystemID {
		t.Errorf("SystemID = %x", info.SystemID)
	}
	wantKID := [16]byte{0, 0, 0, 0, 0x54, 0x7f, 0x2b, 0xa1, 'c', '2', '4', ' ', ' ', ' ', ' ', ' '}
	if len(info.KeyIDs) != 1 || info.KeyIDs[0] != wantKID {
		t.Errorf("KeyIDs = %x, want %x", info.KeyIDs, wantKID)
	}
	// Payload is the 24-byte WidevinePsshData: field 2 (key id) plus field 9
	// (protection scheme).
	wantData := "121000000000547f2ba1633234202020202048f3c6899b06"
	if got := hex.EncodeToString(info.Data); got != wantData {
		t.Errorf("Data = %s, want %s", got, wantData)
	}

	// The placeholder PSSH decodes to the s1/e1 key id.
	raw, _ = base64.StdEncoding.DecodeString(testWidevinePSSHs1e1)
	info, err = ParsePSSH(raw)
	if err != nil {
		t.Fatalf("ParsePSSH(placeholder): %v", err)
	}
	if info.KeyIDs[0] != placeholderKeyID {
		t.Errorf("placeholder key id = %x", info.KeyIDs[0])
	}
}

func TestParsePSSHFormats(t *testing.T) {
	// Bare 16-byte key id.
	kid := bytes.Repeat([]byte{0xab}, 16)
	info, err := ParsePSSH(kid)
	if err != nil {
		t.Fatalf("ParsePSSH(16-byte kid): %v", err)
	}
	if info.Box || len(info.KeyIDs) != 1 || info.KeyIDs[0] != to16(kid) {
		t.Errorf("info = %+v", info)
	}
	if len(info.Data) != 20 || info.Data[0] != 0x08 || info.Data[1] != 0x01 || info.Data[2] != 0x12 || info.Data[3] != 0x10 {
		t.Errorf("synthesised WidevinePsshData = %x", info.Data)
	}

	// Raw WidevinePsshData with two key ids (field 2 repeated).
	var d pbEncoder
	d.bytesField(2, kid)
	d.bytesField(2, bytes.Repeat([]byte{0xcd}, 16))
	info, err = ParsePSSH(d.buf)
	if err != nil {
		t.Fatalf("ParsePSSH(raw WidevinePsshData): %v", err)
	}
	if info.Box || len(info.KeyIDs) != 2 || info.KeyIDs[1] != to16(bytes.Repeat([]byte{0xcd}, 16)) {
		t.Errorf("info = %+v", info)
	}
	if !bytes.Equal(info.Data, d.buf) {
		t.Errorf("Data = %x, want %x", info.Data, d.buf)
	}

	// Version 1 pssh box: key ids are in the box header, data may be empty.
	var box pbEncoder
	var payload pbEncoder
	payload.bytesField(2, kid)
	b := make([]byte, 0, 64)
	total := 4 + 4 + 4 + 16 + 4 + 16 + 4 + len(payload.buf)
	b = append(b, byte(total>>24), byte(total>>16), byte(total>>8), byte(total))
	b = append(b, "pssh"...)
	b = append(b, 1, 0, 0, 0) // version 1
	b = append(b, widevineSystemID[:]...)
	b = append(b, 0, 0, 0, 1) // one key id
	b = append(b, kid...)
	b = append(b, 0, 0, 0, byte(len(payload.buf)))
	b = append(b, payload.buf...)
	_ = box
	info, err = ParsePSSH(b)
	if err != nil {
		t.Fatalf("ParsePSSH(v1 box): %v", err)
	}
	if !info.Box || len(info.KeyIDs) != 1 || info.KeyIDs[0] != to16(kid) {
		t.Errorf("v1 info = %+v", info)
	}
}

func TestParsePSSHErrors(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString(testWidevinePSSHc24)

	// Wrong system id (PlayReady).
	bad := append([]byte(nil), raw...)
	bad[12] = 0x9a
	if _, err := ParsePSSH(bad); err == nil {
		t.Error("PlayReady system id should be rejected")
	}
	// Truncated box.
	if _, err := ParsePSSH(raw[:40]); err == nil {
		t.Error("truncated pssh box should fail")
	}
	// Declared size larger than input.
	big := append([]byte(nil), raw...)
	big[3] = 200
	if _, err := ParsePSSH(big); err == nil {
		t.Error("oversized pssh box should fail")
	}
	// Valid box whose WidevinePsshData has no key id.
	noKid := append([]byte(nil), raw[:34]...)
	noKid[32], noKid[33] = 0x0a, 0x00 // WidevinePsshData with only field 1
	noKid[3] = byte(len(noKid))
	if _, err := ParsePSSH(noKid); err == nil {
		t.Error("pssh without key id should fail")
	}
	// Garbage that is neither a box, a 16-byte kid, nor protobuf.
	if _, err := ParsePSSH([]byte{0xff, 0xff, 0xff}); err == nil {
		t.Error("garbage should fail")
	}
	// Valid protobuf without a key id.
	if _, err := ParsePSSH([]byte{0x48, 0x01}); err == nil {
		t.Error("WidevinePsshData without key ids should fail")
	}
}

func TestBuildLicenseRequest(t *testing.T) {
	dev := testDevice(t)
	raw, _ := base64.StdEncoding.DecodeString(testWidevinePSSHc24)
	pssh, err := ParsePSSH(raw)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1798741821, 0)

	for _, tc := range []struct {
		name   string
		scheme SignatureScheme
	}{
		{"PSS", SignaturePSS},
		{"PKCS1v15", SignaturePKCS1v15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			challenge, reqID, err := BuildLicenseRequest(dev, pssh, now, tc.scheme)
			if err != nil {
				t.Fatalf("BuildLicenseRequest: %v", err)
			}
			if len(reqID) != 32 {
				t.Fatalf("Android request id length = %d, want 32 hex chars", len(reqID))
			}
			for _, c := range reqID {
				if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'F') {
					t.Fatalf("request id %q is not uppercase hex", reqID)
				}
			}

			// SignedMessage
			sm, err := parseProto(challenge)
			if err != nil {
				t.Fatalf("SignedMessage: %v", err)
			}
			if typ, _ := firstVarint(sm, 1); typ != signedMessageRequest {
				t.Errorf("SignedMessage.type = %d, want %d", typ, signedMessageRequest)
			}
			msg := firstBytes(sm, 2)
			sig := firstBytes(sm, 3)
			if len(msg) == 0 || len(sig) != 256 {
				t.Fatalf("msg=%d bytes sig=%d bytes, want msg and 256-byte signature", len(msg), len(sig))
			}
			digest := sha1.Sum(msg)
			pub := &dev.PrivateKey.PublicKey
			switch tc.scheme {
			case SignaturePSS:
				err = rsa.VerifyPSS(pub, crypto.SHA1, digest[:], sig, &rsa.PSSOptions{SaltLength: sha1.Size, Hash: crypto.SHA1})
			case SignaturePKCS1v15:
				err = rsa.VerifyPKCS1v15(pub, crypto.SHA1, digest[:], sig)
			}
			if err != nil {
				t.Errorf("signature does not verify: %v", err)
			}
			// A signature from one scheme must not verify as the other.
			other := rsa.VerifyPSS(pub, crypto.SHA1, digest[:], sig, &rsa.PSSOptions{SaltLength: sha1.Size, Hash: crypto.SHA1})
			if tc.scheme == SignaturePKCS1v15 && other == nil {
				t.Error("PKCS1v15 signature unexpectedly verified as PSS")
			}

			// LicenseRequest
			lr, err := parseProto(msg)
			if err != nil {
				t.Fatalf("LicenseRequest: %v", err)
			}
			if !bytes.Equal(firstBytes(lr, 1), dev.ClientID) {
				t.Error("client_id (field 1) is not the device client id")
			}
			if v, _ := firstVarint(lr, 3); v != licenseRequestTypeNew {
				t.Errorf("type (field 3) = %d, want NEW (1)", v)
			}
			if v, _ := firstVarint(lr, 4); v != uint64(now.Unix()) {
				t.Errorf("request_time (field 4) = %d, want %d", v, now.Unix())
			}
			if v, _ := firstVarint(lr, 6); v != protocolVersion21 {
				t.Errorf("protocol_version (field 6) = %d, want %d", v, protocolVersion21)
			}
			if v, ok := firstVarint(lr, 7); !ok || v == 0 || v > (1<<31) {
				t.Errorf("key_control_nonce (field 7) = %d, want 1..2^31", v)
			}

			// content_id = field 2 -> widevine_pssh_data = field 1
			cid, err := parseProto(firstBytes(lr, 2))
			if err != nil {
				t.Fatalf("content_id: %v", err)
			}
			pd, err := parseProto(firstBytes(cid, 1))
			if err != nil {
				t.Fatalf("widevine_pssh_data: %v", err)
			}
			if !bytes.Equal(firstBytes(pd, 1), pssh.Data) {
				t.Errorf("pssh_data = %x, want %x", firstBytes(pd, 1), pssh.Data)
			}
			if v, _ := firstVarint(pd, 2); v != licenseTypeStreaming {
				t.Errorf("license_type = %d, want STREAMING (1)", v)
			}
			if !bytes.Equal(firstBytes(pd, 3), reqID) {
				t.Errorf("embedded request_id = %q, want %q", firstBytes(pd, 3), reqID)
			}
		})
	}
}

func TestNewRequestIDChrome(t *testing.T) {
	a := newRequestID(DeviceTypeChrome)
	b := newRequestID(DeviceTypeChrome)
	if len(a) != 16 || len(b) != 16 {
		t.Fatalf("chrome request ids are %d and %d bytes, want 16", len(a), len(b))
	}
	if bytes.Equal(a, b) {
		t.Error("two chrome request ids are identical")
	}
	// Android ids embed a counter, so consecutive ones differ.
	c, d := newRequestID(DeviceTypeAndroid), newRequestID(DeviceTypeAndroid)
	if bytes.Equal(c, d) {
		t.Error("two android request ids are identical")
	}
}

func TestBuildLicenseRequestErrors(t *testing.T) {
	dev := testDevice(t)
	raw, _ := base64.StdEncoding.DecodeString(testWidevinePSSHc24)
	pssh, _ := ParsePSSH(raw)
	if _, _, err := BuildLicenseRequest(nil, pssh, time.Now(), SignaturePSS); err == nil {
		t.Error("nil device should fail")
	}
	if _, _, err := BuildLicenseRequest(&Device{}, pssh, time.Now(), SignaturePSS); err == nil {
		t.Error("device without key should fail")
	}
	if _, _, err := BuildLicenseRequest(dev, nil, time.Now(), SignaturePSS); err == nil {
		t.Error("nil pssh should fail")
	}
}

// makeLicenseSignedMessage builds a SignedMessage(License) with the given key
// containers and wrapped session key for tests.
func makeLicenseSignedMessage(t *testing.T, sessionKey []byte, containers ...pbEncoder) []byte {
	t.Helper()
	var lic pbEncoder
	var id pbEncoder
	id.bytesField(1, []byte("request-id"))
	lic.bytesField(1, id.buf) // License.id
	for _, c := range containers {
		lic.bytesField(3, c.buf) // License.key
	}
	var sm pbEncoder
	sm.varintField(1, signedMessageLicense)
	sm.bytesField(2, lic.buf)
	sm.bytesField(3, []byte("hmac"))
	if sessionKey != nil {
		sm.bytesField(4, sessionKey) // SignedMessage.session_key
	}
	return sm.buf
}

// keyContainer encodes one License.KeyContainer.
func keyContainer(kid, iv, key []byte, keyType int) pbEncoder {
	var c pbEncoder
	c.bytesField(1, kid)
	if iv != nil {
		c.bytesField(2, iv)
	}
	c.bytesField(3, key)
	c.varintField(4, uint64(keyType))
	return c
}

func TestAESCMACVectors(t *testing.T) {
	// RFC 4493 test vectors.
	key, _ := hex.DecodeString("2b7e151628aed2a6abf7158809cf4f3c")
	msg, _ := hex.DecodeString("6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411e5fbc1191a0a52eff69f2445df4f9b17ad2b417be66c3710")
	cases := []struct {
		n    int
		want string
	}{
		{0, "bb1d6929e95937287fa37d129b756746"},
		{16, "070a16b46b4d4144f79bdd9dd04a287c"},
		{40, "dfa66747de9ae63030ca32611497c827"},
		{64, "51f0bebf7e3b9d92fc49741779363cfe"},
	}
	for _, tc := range cases {
		got, err := aesCMAC(key, msg[:tc.n])
		if err != nil {
			t.Fatalf("aesCMAC(%d bytes): %v", tc.n, err)
		}
		if hex.EncodeToString(got) != tc.want {
			t.Errorf("aesCMAC(%d bytes) = %x, want %s", tc.n, got, tc.want)
		}
	}
}

func TestParseLicenseResponse(t *testing.T) {
	signingKey := bytes.Repeat([]byte{0x22}, 16)
	encContent := bytes.Repeat([]byte{0x55}, 32)
	encSigning := bytes.Repeat([]byte{0x66}, 80)
	kid := bytes.Repeat([]byte{0x33}, 16)
	iv := bytes.Repeat([]byte{0x44}, 16)

	signed := makeLicenseSignedMessage(t, []byte("wrapped-session-key"),
		keyContainer(bytes.Repeat([]byte{0x99}, 16), iv, encSigning, 1),
		keyContainer(kid, iv, encContent, keyTypeContent),
	)
	lic, err := ParseLicenseResponse(signed)
	if err != nil {
		t.Fatalf("ParseLicenseResponse: %v", err)
	}
	if len(lic.Keys) != 2 {
		t.Fatalf("got %d keys, want 2", len(lic.Keys))
	}
	if string(lic.SessionKey) != "wrapped-session-key" {
		t.Errorf("SessionKey = %q", lic.SessionKey)
	}
	k := lic.Keys[1]
	if k.Type != keyTypeContent || !bytes.Equal(k.Key, encContent) || k.KeyID != to16(kid) || !bytes.Equal(k.IV, iv) {
		t.Errorf("content key container = %+v", k)
	}
	// pick() prefers the CONTENT key even when a SIGNING key comes first.
	if picked := lic.Keys.pick(); picked == nil || picked.Type != keyTypeContent || !bytes.Equal(picked.Key, encContent) {
		t.Errorf("pick() = %+v, want the content container", picked)
	}
	// A license with only a signing key falls back to it.
	only, err := ParseLicenseResponse(makeLicenseSignedMessage(t, nil, keyContainer(nil, nil, signingKey, 1)))
	if err != nil {
		t.Fatalf("ParseLicenseResponse(signing only): %v", err)
	}
	if picked := only.Keys.pick(); picked == nil || !bytes.Equal(picked.Key, signingKey) || len(picked.IV) != 0 {
		t.Errorf("pick() = %+v, want the signing container", picked)
	}
}

// encryptKey reproduces the Widevine key wrapping: AES-128-CBC with PKCS#7
// padding under the AES-CMAC encryption key derived from the session key.
func encryptKey(t *testing.T, sessionKey, request, iv, key []byte) []byte {
	t.Helper()
	encKey, err := aesCMAC(sessionKey, encryptionContext(request))
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(key)%aes.BlockSize
	padded := append(append([]byte{}, key...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out
}

func TestLicenseContentKeyDecrypt(t *testing.T) {
	dev := testDevice(t)
	request := []byte("the exact LicenseRequest bytes that were sent")
	sessionKey := bytes.Repeat([]byte{0x42}, 16)
	iv := bytes.Repeat([]byte{0x07}, 16)
	contentKey := bytes.Repeat([]byte{0x11}, 16)
	kid := bytes.Repeat([]byte{0x33}, 16)

	encContent := encryptKey(t, sessionKey, request, iv, contentKey)
	if len(encContent) != 32 {
		t.Fatalf("encrypted 16-byte key is %d bytes, want 32 (16 + padding)", len(encContent))
	}
	encSigning := encryptKey(t, sessionKey, request, iv, bytes.Repeat([]byte{0x77}, 32))
	wrapped, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, &dev.PrivateKey.PublicKey, sessionKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	signed := makeLicenseSignedMessage(t, wrapped,
		keyContainer(bytes.Repeat([]byte{0x99}, 16), iv, encSigning, 1),
		keyContainer(kid, iv, encContent, keyTypeContent),
	)
	lic, err := ParseLicenseResponse(signed)
	if err != nil {
		t.Fatalf("ParseLicenseResponse: %v", err)
	}
	ck, err := lic.ContentKey(dev, request)
	if err != nil {
		t.Fatalf("ContentKey: %v", err)
	}
	if !bytes.Equal(ck.Key, contentKey) {
		t.Errorf("content key = %x, want %x", ck.Key, contentKey)
	}
	if ck.KeyID != to16(kid) || ck.Type != keyTypeContent {
		t.Errorf("content key metadata = %+v", ck)
	}
	// The parsed license is not mutated: Key still holds the ciphertext.
	if !bytes.Equal(lic.Keys[1].Key, encContent) {
		t.Error("ContentKey mutated the parsed license")
	}

	// A zero-length IV behaves like an all-zero IV.
	encZeroIV := encryptKey(t, sessionKey, request, make([]byte, 16), contentKey)
	zeroIV, err := ParseLicenseResponse(makeLicenseSignedMessage(t, wrapped, keyContainer(kid, nil, encZeroIV, keyTypeContent)))
	if err != nil {
		t.Fatal(err)
	}
	if ck, err := zeroIV.ContentKey(dev, request); err != nil || !bytes.Equal(ck.Key, contentKey) {
		t.Errorf("zero IV: key = %x, err = %v", ck, err)
	}

	// Wrong request bytes derive the wrong encryption key.
	if ck, err := lic.ContentKey(dev, []byte("some other request")); err == nil && bytes.Equal(ck.Key, contentKey) {
		t.Error("decrypting with the wrong request bytes should not yield the content key")
	}
	// Another device key cannot unwrap the session key.
	other := testDevice(t)
	otherKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	other.PrivateKey = otherKey
	if _, err := lic.ContentKey(other, request); err == nil {
		t.Error("a different device key should fail to unwrap the session key")
	}
}

func TestParseLicenseResponseErrors(t *testing.T) {
	dev := testDevice(t)
	// Wrong SignedMessage type (ERROR_RESPONSE = 3).
	var sm pbEncoder
	sm.varintField(1, 3)
	sm.bytesField(2, []byte{0x08, 0x01})
	if _, err := ParseLicenseResponse(sm.buf); err == nil {
		t.Error("ERROR_RESPONSE SignedMessage should be rejected")
	}
	// LICENSE message with no key containers.
	if _, err := ParseLicenseResponse(makeLicenseSignedMessage(t, []byte("k"))); err == nil {
		t.Error("license without keys should fail")
	}
	// Empty payload.
	var empty pbEncoder
	empty.varintField(1, signedMessageLicense)
	if _, err := ParseLicenseResponse(empty.buf); err == nil {
		t.Error("SignedMessage without payload should fail")
	}
	// Truncated protobuf.
	if _, err := ParseLicenseResponse([]byte{0x12, 0x20, 0x01}); err == nil {
		t.Error("truncated SignedMessage should fail")
	}

	// ContentKey needs a session key and a usable device.
	noSession, err := ParseLicenseResponse(makeLicenseSignedMessage(t, nil, keyContainer(nil, nil, bytes.Repeat([]byte{1}, 32), keyTypeContent)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noSession.ContentKey(dev, []byte("req")); err == nil {
		t.Error("ContentKey without a session key should fail")
	}
	short, err := ParseLicenseResponse(makeLicenseSignedMessage(t, []byte("bad"), keyContainer(nil, nil, []byte{1, 2, 3}, keyTypeContent)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := short.ContentKey(dev, []byte("req")); err == nil {
		t.Error("ContentKey with bad session key/key length should fail")
	}
	if _, err := short.ContentKey(nil, []byte("req")); err == nil {
		t.Error("ContentKey with nil device should fail")
	}
}

func TestDecodeLicenseBody(t *testing.T) {
	rawKey := bytes.Repeat([]byte{0x5a}, 32)
	signed := makeLicenseSignedMessage(t, []byte("sk"), keyContainer(bytes.Repeat([]byte{0x33}, 16), bytes.Repeat([]byte{0x44}, 16), rawKey, keyTypeContent))

	check := func(name string, body []byte, wantErr bool) {
		t.Helper()
		lic, err := decodeLicenseBody(body)
		if wantErr {
			if err == nil {
				t.Errorf("%s: expected an error", name)
			}
			return
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		if len(lic.Keys) != 1 || !bytes.Equal(lic.Keys[0].Key, rawKey) || string(lic.SessionKey) != "sk" {
			t.Errorf("%s: license = %+v", name, lic)
		}
	}

	check("raw SignedMessage", signed, false)
	check("base64 text", []byte(base64.StdEncoding.EncodeToString(signed)), false)
	check("base64 with newline", []byte(base64.StdEncoding.EncodeToString(signed)+"\n"), false)
	env, _ := json.Marshal(map[string]any{"license": base64.StdEncoding.EncodeToString(signed), "status": 0})
	check("JSON envelope", env, false)
	nested, _ := json.Marshal(map[string]any{"license-responses": []map[string]any{{"license": base64.StdEncoding.EncodeToString(signed)}}})
	check("nested JSON envelope", nested, false)
	check("empty", nil, true)
	check("garbage", []byte("not a license"), true)
	check("JSON without license", []byte(`{"status":0}`), true)
	check("invalid base64 in JSON", []byte(`{"license":"!!!"}`), true)
}

func TestSignatureSchemeString(t *testing.T) {
	if !strings.Contains(SignaturePSS.String(), "PSS") || !strings.Contains(SignaturePKCS1v15.String(), "PKCS1") {
		t.Errorf("scheme names = %q, %q", SignaturePSS, SignaturePKCS1v15)
	}
}
