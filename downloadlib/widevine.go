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
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// Widevine license protocol support: PSSH parsing, LicenseRequest /
// SignedMessage encoding and License response parsing. Field numbers follow
// the Widevine license_protocol.proto definitions.

// Widevine PSSH system id (edef8ba9-79d6-4ace-a3c8-27dcd51d21ed).
var widevineSystemID = [16]byte{
	0xed, 0xef, 0x8b, 0xa9, 0x79, 0xd6, 0x4a, 0xce,
	0xa3, 0xc8, 0x27, 0xdc, 0xd5, 0x1d, 0x21, 0xed,
}

const (
	licenseRequestTypeNew  = 1 // LicenseRequest.RequestType.NEW
	licenseTypeStreaming   = 1 // LicenseType.STREAMING
	protocolVersion21      = 21
	widevinePSSHBoxHeader  = 32 // size(4) type(4) version/flags(4) system id(16) data size(4)
	keyTypeContent         = 2  // License.KeyContainer.KeyType.CONTENT
	signedMessageRequest   = 1  // SignedMessage.MessageType.LICENSE_REQUEST
	signedMessageLicense   = 2  // SignedMessage.MessageType.LICENSE
	widevinePSSHDataFieldK = 2  // WidevinePsshData.key_id
)

// SignatureScheme selects how the LicenseRequest bytes are signed.
type SignatureScheme int

const (
	// SignaturePSS is RSASSA-PSS with SHA-1 (salt length 20), which is what
	// Android OEMCrypto and pywidevine produce.
	SignaturePSS SignatureScheme = iota
	// SignaturePKCS1v15 is RSASSA-PKCS1-v1_5 with SHA-1.
	SignaturePKCS1v15
)

// String returns the scheme name used in log messages.
func (s SignatureScheme) String() string {
	if s == SignaturePKCS1v15 {
		return "PKCS1v15-SHA1"
	}
	return "PSS-SHA1"
}

// PSSHInfo is a parsed Widevine PSSH. A pssh box carries a WidevinePsshData
// blob in its payload; a bare WidevinePsshData payload is also accepted.
type PSSHInfo struct {
	Box      bool     // true when the input was a full pssh box
	SystemID [16]byte // zero unless Box
	KeyIDs   [][16]byte
	Data     []byte // serialized WidevinePsshData (the "PSSH data blob")
}

// ParsePSSH parses a Widevine pssh box, a WidevinePsshData blob, or a bare
// 16-byte key id.
func ParsePSSH(b []byte) (*PSSHInfo, error) {
	if len(b) >= 8 && string(b[4:8]) == "pssh" {
		return parsePSSHBox(b)
	}
	if len(b) == 16 {
		// A bare key id: wrap it the way pywidevine does for a lone KID.
		var d pbEncoder
		d.varintField(1, 1) // algorithm = AESCTR
		d.bytesField(widevinePSSHDataFieldK, b)
		info := &PSSHInfo{Data: d.buf}
		info.KeyIDs = [][16]byte{to16(b)}
		return info, nil
	}
	kids, err := parseWidevinePsshData(b)
	if err != nil {
		return nil, err
	}
	if len(kids) == 0 {
		return nil, errors.New("widevine: PSSH carries no key id")
	}
	return &PSSHInfo{KeyIDs: kids, Data: append([]byte(nil), b...)}, nil
}

func parsePSSHBox(b []byte) (*PSSHInfo, error) {
	size := int(binary.BigEndian.Uint32(b[0:4]))
	if size == 0 || size > len(b) || size < widevinePSSHBoxHeader {
		return nil, fmt.Errorf("widevine: pssh box size %d is invalid for %d bytes", size, len(b))
	}
	box := b[:size]
	version := box[8]
	info := &PSSHInfo{Box: true}
	copy(info.SystemID[:], box[12:28])
	if info.SystemID != widevineSystemID {
		return nil, fmt.Errorf("widevine: pssh system id %x is not Widevine", info.SystemID)
	}
	off := 28
	if version > 0 {
		if len(box)-off < 4 {
			return nil, errors.New("widevine: truncated pssh v1 key id count")
		}
		n := int(binary.BigEndian.Uint32(box[off : off+4]))
		off += 4
		if n < 0 || n > (len(box)-off)/16 {
			return nil, fmt.Errorf("widevine: pssh v1 declares %d key ids, box too small", n)
		}
		for i := 0; i < n; i++ {
			info.KeyIDs = append(info.KeyIDs, to16(box[off+i*16:off+i*16+16]))
		}
		off += n * 16
	}
	if len(box)-off < 4 {
		return nil, errors.New("widevine: truncated pssh data size")
	}
	dataSize := int(binary.BigEndian.Uint32(box[off : off+4]))
	off += 4
	if dataSize < 0 || dataSize > len(box)-off {
		return nil, fmt.Errorf("widevine: pssh data size %d exceeds box (%d bytes left)", dataSize, len(box)-off)
	}
	info.Data = append([]byte(nil), box[off:off+dataSize]...)
	dataKids, err := parseWidevinePsshData(info.Data)
	if err != nil {
		return nil, err
	}
	if len(info.KeyIDs) == 0 {
		info.KeyIDs = dataKids
	}
	if len(info.KeyIDs) == 0 {
		return nil, errors.New("widevine: PSSH carries no key id")
	}
	return info, nil
}

// parseWidevinePsshData extracts the key ids (field 2) from a serialized
// WidevinePsshData message.
func parseWidevinePsshData(data []byte) ([][16]byte, error) {
	fields, err := parseProto(data)
	if err != nil {
		return nil, fmt.Errorf("widevine: parse WidevinePsshData: %w", err)
	}
	var kids [][16]byte
	for _, kb := range allBytes(fields, widevinePSSHDataFieldK) {
		if len(kb) == 16 {
			kids = append(kids, to16(kb))
		}
	}
	return kids, nil
}

func to16(b []byte) [16]byte {
	var k [16]byte
	copy(k[:], b)
	return k
}

var requestCounter uint64

// newRequestID builds the LicenseRequest request id. Android devices encode
// 16 bytes as 32 uppercase hex characters (random prefix, zero, counter);
// Chrome devices use 16 random bytes, as pywidevine does.
func newRequestID(deviceType byte) []byte {
	if deviceType == DeviceTypeChrome {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		return b
	}
	var raw [16]byte
	_, _ = rand.Read(raw[0:4])
	binary.LittleEndian.PutUint64(raw[8:16], atomic.AddUint64(&requestCounter, 1))
	out := make([]byte, 32)
	hex.Encode(out, raw[:])
	for i, c := range out {
		if c >= 'a' && c <= 'f' {
			out[i] = c - ('a' - 'A')
		}
	}
	return out
}

// BuildLicenseRequest builds a Widevine SignedMessage wrapping a
// LicenseRequest for pssh, signed with the device key.
//
// Layout (license_protocol.proto):
//
//	LicenseRequest: client_id=1, content_id=2, type=3 (NEW), request_time=4,
//	  protocol_version=6 (VERSION_2_1), key_control_nonce=7
//	content_id.widevine_pssh_data=1 { pssh_data=1, license_type=2, request_id=3 }
//	SignedMessage: type=1 (LICENSE_REQUEST), msg=2, signature=3
func BuildLicenseRequest(dev *Device, pssh *PSSHInfo, now time.Time, scheme SignatureScheme) (challenge []byte, requestID []byte, err error) {
	if dev == nil || dev.PrivateKey == nil || len(dev.ClientID) == 0 {
		return nil, nil, errors.New("widevine: device has no client id or private key")
	}
	if pssh == nil || len(pssh.Data) == 0 {
		return nil, nil, errors.New("widevine: PSSH has no data")
	}
	requestID = newRequestID(dev.Type)

	var psshData pbEncoder
	psshData.bytesField(1, pssh.Data)             // pssh_data
	psshData.varintField(2, licenseTypeStreaming) // license_type = STREAMING
	psshData.bytesField(3, requestID)             // request_id
	var contentID pbEncoder
	contentID.bytesField(1, psshData.buf) // widevine_pssh_data

	var nonceBytes [4]byte
	_, _ = rand.Read(nonceBytes[:])
	nonce := uint64(binary.BigEndian.Uint32(nonceBytes[:])&0x7fffffff) + 1 // 1..2^31

	var req pbEncoder
	req.bytesField(1, dev.ClientID)           // client_id
	req.bytesField(2, contentID.buf)          // content_id
	req.varintField(3, licenseRequestTypeNew) // type = NEW
	req.int64Field(4, now.Unix())             // request_time
	req.varintField(6, protocolVersion21)     // protocol_version = VERSION_2_1
	req.varintField(7, nonce)                 // key_control_nonce
	msg := req.buf

	digest := sha1.Sum(msg) // #nosec G401 -- the Widevine protocol signs SHA-1 digests
	var sig []byte
	if scheme == SignaturePKCS1v15 {
		sig, err = rsa.SignPKCS1v15(rand.Reader, dev.PrivateKey, crypto.SHA1, digest[:])
	} else {
		sig, err = rsa.SignPSS(rand.Reader, dev.PrivateKey, crypto.SHA1, digest[:], &rsa.PSSOptions{
			SaltLength: sha1.Size,
			Hash:       crypto.SHA1,
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("widevine: sign license request: %w", err)
	}

	var sm pbEncoder
	sm.varintField(1, signedMessageRequest) // type = LICENSE_REQUEST
	sm.bytesField(2, msg)                   // msg
	sm.bytesField(3, sig)                   // signature
	return sm.buf, requestID, nil
}

// ContentKey is one key container from a Widevine License. Apple (like most
// Widevine servers) stores the key AES-CBC encrypted under a per-request
// encryption key; License.ContentKey decrypts it.
type ContentKey struct {
	KeyID [16]byte // License.KeyContainer.id (zero if the server omitted it)
	Key   []byte   // License.KeyContainer.key (encrypted until unwrapped)
	IV    []byte   // License.KeyContainer.iv
	Type  int      // License.KeyContainer.type (2 = CONTENT)
}

// LicenseKeys is the list of key containers carried by a license.
type LicenseKeys []ContentKey

// pick returns the content key container: the CONTENT key if there is one,
// otherwise the first key.
func (keys LicenseKeys) pick() *ContentKey {
	var fallback *ContentKey
	for i := range keys {
		k := &keys[i]
		if k.Type == keyTypeContent {
			return k
		}
		if fallback == nil {
			fallback = k
		}
	}
	return fallback
}

// License is a parsed Widevine SignedMessage(License).
type License struct {
	Keys       LicenseKeys
	SessionKey []byte // RSA-OAEP wrapped AES session key (SignedMessage.session_key, field 4)
}

// signedMessagePayload returns SignedMessage.msg (field 2).
func signedMessagePayload(signed []byte) ([]byte, error) {
	fields, err := parseProto(signed)
	if err != nil {
		return nil, fmt.Errorf("widevine: parse SignedMessage: %w", err)
	}
	msg := firstBytes(fields, 2)
	if len(msg) == 0 {
		return nil, errors.New("widevine: SignedMessage has no payload")
	}
	return msg, nil
}

// ParseLicenseResponse parses a Widevine SignedMessage(License).
func ParseLicenseResponse(signed []byte) (*License, error) {
	fields, err := parseProto(signed)
	if err != nil {
		return nil, fmt.Errorf("widevine: parse SignedMessage: %w", err)
	}
	typ, _ := firstVarint(fields, 1)
	if typ != 0 && typ != signedMessageLicense {
		return nil, fmt.Errorf("widevine: SignedMessage type is %d, want LICENSE (%d)", typ, signedMessageLicense)
	}
	msg := firstBytes(fields, 2)
	if len(msg) == 0 {
		return nil, errors.New("widevine: SignedMessage has no payload")
	}
	lf, err := parseProto(msg)
	if err != nil {
		return nil, fmt.Errorf("widevine: parse License: %w", err)
	}
	lic := &License{SessionKey: append([]byte(nil), firstBytes(fields, 4)...)}
	for _, f := range lf {
		if f.Num != 3 || f.Wire != wireBytes {
			continue // License.key is field 3
		}
		kf, err := parseProto(f.Bytes)
		if err != nil {
			return nil, fmt.Errorf("widevine: parse KeyContainer: %w", err)
		}
		k := ContentKey{
			Key: append([]byte(nil), firstBytes(kf, 3)...), // key = field 3
			IV:  append([]byte(nil), firstBytes(kf, 2)...), // iv = field 2
		}
		if kid := firstBytes(kf, 1); len(kid) == 16 { // id = field 1
			k.KeyID = to16(kid)
		}
		if t, ok := firstVarint(kf, 4); ok { // type = field 4
			k.Type = int(t)
		}
		lic.Keys = append(lic.Keys, k)
	}
	if len(lic.Keys) == 0 {
		return nil, errors.New("widevine: license contains no keys")
	}
	return lic, nil
}

// ContentKey selects the content key container, decrypts its key and returns
// it with Key replaced by the plaintext 16-byte content key.
//
// Widevine wraps a random AES session key with the device's RSA key
// (SignedMessage.session_key, RSA-OAEP SHA-1). The encryption key is
// AES-CMAC(session_key, 0x01 || "ENCRYPTION" || 0x00 || request || 128), where
// request is the LicenseRequest these keys answer, and each key container is
// AES-CBC(enc_key, iv=container.iv) with PKCS#7 padding.
func (lic *License) ContentKey(dev *Device, request []byte) (*ContentKey, error) {
	k := lic.Keys.pick()
	if k == nil {
		return nil, errors.New("widevine: license contains no keys")
	}
	if dev == nil || dev.PrivateKey == nil {
		return nil, errors.New("widevine: device has no private key")
	}
	if len(lic.SessionKey) == 0 {
		return nil, errors.New("widevine: license has no session key")
	}
	sessionKey, err := rsa.DecryptOAEP(sha1.New(), nil, dev.PrivateKey, lic.SessionKey, nil)
	if err != nil {
		return nil, fmt.Errorf("widevine: decrypt license session key: %w", err)
	}
	key, err := decryptKeyContainer(sessionKey, request, k.IV, k.Key)
	if err != nil {
		return nil, err
	}
	out := *k
	out.Key = key
	return &out, nil
}

// decryptKeyContainer derives the encryption key and decrypts one key
// container's key material.
func decryptKeyContainer(sessionKey, request, iv, ciphertext []byte) ([]byte, error) {
	if len(sessionKey) != 16 {
		return nil, fmt.Errorf("widevine: session key is %d bytes, want 16", len(sessionKey))
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("widevine: encrypted key is %d bytes, not a multiple of the AES block size", len(ciphertext))
	}
	switch len(iv) {
	case 0:
		iv = make([]byte, aes.BlockSize) // KeyContainer.iv defaults to zero
	case aes.BlockSize:
	default:
		return nil, fmt.Errorf("widevine: key container iv is %d bytes, want 16", len(iv))
	}
	encKey, err := aesCMAC(sessionKey, encryptionContext(request))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	return pkcs7Unpad(plain, aes.BlockSize)
}

// encryptionContext is "ENCRYPTION" || 0x00 || request || 128 (the 128-bit key
// size as a big-endian uint32), prefixed with counter byte 1.
func encryptionContext(request []byte) []byte {
	ctx := make([]byte, 0, 1+len("ENCRYPTION")+1+len(request)+4)
	ctx = append(ctx, 1) // CMAC derivation counter
	ctx = append(ctx, "ENCRYPTION"...)
	ctx = append(ctx, 0)
	ctx = append(ctx, request...)
	ctx = append(ctx, 0, 0, 0, 128) // 16 * 8, big-endian
	return ctx
}

func pkcs7Unpad(b []byte, blockSize int) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("widevine: empty padded key")
	}
	n := int(b[len(b)-1])
	if n == 0 || n > blockSize || n > len(b) {
		return nil, errors.New("widevine: bad key padding")
	}
	for _, c := range b[len(b)-n:] {
		if int(c) != n {
			return nil, errors.New("widevine: bad key padding")
		}
	}
	return b[:len(b)-n], nil
}

// aesCMAC computes RFC 4493 AES-CMAC with a 128-bit key.
func aesCMAC(key, msg []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	var zero, l [aes.BlockSize]byte
	block.Encrypt(l[:], zero[:])
	k1 := cmacSubkey(l)
	k2 := cmacSubkey(k1)

	n := (len(msg) + aes.BlockSize - 1) / aes.BlockSize
	complete := len(msg) > 0 && len(msg)%aes.BlockSize == 0
	if n == 0 {
		n = 1
	}
	var last [aes.BlockSize]byte
	tail := msg[(n-1)*aes.BlockSize:]
	if complete {
		copy(last[:], tail)
		for i := range last {
			last[i] ^= k1[i]
		}
	} else {
		copy(last[:], tail)
		last[len(tail)] = 0x80
		for i := range last {
			last[i] ^= k2[i]
		}
	}
	var x [aes.BlockSize]byte
	for i := 0; i < n-1; i++ {
		for j := 0; j < aes.BlockSize; j++ {
			x[j] ^= msg[i*aes.BlockSize+j]
		}
		block.Encrypt(x[:], x[:])
	}
	for j := 0; j < aes.BlockSize; j++ {
		x[j] ^= last[j]
	}
	block.Encrypt(x[:], x[:])
	return x[:], nil
}

func cmacSubkey(in [aes.BlockSize]byte) [aes.BlockSize]byte {
	var out [aes.BlockSize]byte
	var carry byte
	for i := aes.BlockSize - 1; i >= 0; i-- {
		out[i] = in[i]<<1 | carry
		carry = in[i] >> 7
	}
	if in[0]&0x80 != 0 {
		out[aes.BlockSize-1] ^= 0x87
	}
	return out
}

// decodeLicenseBody accepts the shapes Apple's license endpoints return: a
// raw SignedMessage, a JSON envelope carrying a base64 license, or base64
// text.
func decodeLicenseBody(body []byte) (*License, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("empty license response")
	}
	var raw []byte
	if trimmed[0] == '{' {
		var env struct {
			License          string `json:"license"`
			LicenseResponses []struct {
				License string `json:"license"`
			} `json:"license-responses"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("decode license JSON: %w", err)
		}
		if env.License != "" {
			raw = []byte(env.License)
		} else if len(env.LicenseResponses) > 0 && env.LicenseResponses[0].License != "" {
			raw = []byte(env.LicenseResponses[0].License)
		} else {
			return nil, fmt.Errorf("license JSON has no license field: %s", snippet(trimmed))
		}
	} else {
		raw = trimmed
	}
	if lic, err := ParseLicenseResponse(raw); err == nil {
		return lic, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		dec, err := enc.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil {
			continue
		}
		if lic, err := ParseLicenseResponse(dec); err == nil {
			return lic, nil
		}
	}
	return nil, fmt.Errorf("unrecognised license response: %s", snippet(raw))
}
