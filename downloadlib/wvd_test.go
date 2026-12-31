package downloadlib

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"path/filepath"
	"testing"
)

// TestLoadDeviceRealWVD loads a real pywidevine .wvd dump (the Android L3
// device gamdl ships as its default). The file is in testdata/default.wvd.
func TestLoadDeviceRealWVD(t *testing.T) {
	dev, err := LoadDevice(filepath.Join("testdata", "default.wvd"))
	if err != nil {
		t.Fatalf("LoadDevice: %v", err)
	}
	if dev.Type != DeviceTypeAndroid {
		t.Errorf("Type = %d, want ANDROID (%d)", dev.Type, DeviceTypeAndroid)
	}
	if dev.SecurityLevel != 3 {
		t.Errorf("SecurityLevel = %d, want 3", dev.SecurityLevel)
	}
	if dev.PrivateKey == nil {
		t.Fatal("PrivateKey is nil")
	}
	if got := dev.PrivateKey.N.BitLen(); got != 2048 {
		t.Errorf("RSA key size = %d bits, want 2048", got)
	}
	if err := dev.PrivateKey.Validate(); err != nil {
		t.Errorf("private key does not validate: %v", err)
	}
	// ClientID is the ClientIdentification protobuf: field 2 (token, a signed
	// DRM certificate) and field 3 (client_info name/value pairs) are present.
	fields, err := parseProto(dev.ClientID)
	if err != nil {
		t.Fatalf("ClientID is not valid protobuf: %v", err)
	}
	if len(firstBytes(fields, 2)) < 100 {
		t.Errorf("ClientID token field is only %d bytes", len(firstBytes(fields, 2)))
	}
	if len(allBytes(fields, 3)) == 0 {
		t.Error("ClientID has no client_info entries")
	}
	if len(dev.ClientID) < 1000 {
		t.Errorf("ClientID length = %d, suspiciously small", len(dev.ClientID))
	}
}

// TestDefaultDevice checks the device embedded in the binary, which the CLIs
// use when WIDEVINE_DEVICE is not set.
func TestDefaultDevice(t *testing.T) {
	dev, err := DefaultDevice()
	if err != nil {
		t.Fatalf("DefaultDevice: %v", err)
	}
	if dev.Type != DeviceTypeAndroid || dev.SecurityLevel != 3 {
		t.Errorf("Type/SecurityLevel = %d/%d, want ANDROID/3", dev.Type, dev.SecurityLevel)
	}
	if dev.PrivateKey == nil || dev.PrivateKey.N.BitLen() != 2048 || len(dev.ClientID) < 1000 {
		t.Errorf("device looks incomplete: key=%v clientID=%d bytes", dev.PrivateKey != nil, len(dev.ClientID))
	}
	// Each call returns an independent device.
	other, err := DefaultDevice()
	if err != nil || other == dev || other.PrivateKey == dev.PrivateKey {
		t.Errorf("DefaultDevice should return a fresh device each call (err %v)", err)
	}
}

// makeTestWVD builds a v1 or v2 .wvd container around a fresh RSA key.
func makeTestWVD(t *testing.T, version byte, deviceType byte, level byte, pkcs8 bool) ([]byte, *rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	var pk []byte
	if pkcs8 {
		pk, err = x509.MarshalPKCS8PrivateKey(key)
	} else {
		pk = x509.MarshalPKCS1PrivateKey(key)
	}
	if err != nil {
		t.Fatal(err)
	}
	clientID := []byte{0x12, 0x04, 0xde, 0xad, 0xbe, 0xef, 0x1a, 0x02, 0x08, 0x01}
	var out []byte
	out = append(out, "WVD"...)
	out = append(out, version, deviceType, level, 0)
	out = binary.BigEndian.AppendUint16(out, uint16(len(pk)))
	out = append(out, pk...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(clientID)))
	out = append(out, clientID...)
	if version == 1 {
		vmp := []byte{1, 2, 3, 4}
		out = binary.BigEndian.AppendUint16(out, uint16(len(vmp)))
		out = append(out, vmp...)
	}
	return out, key, clientID
}

func TestParseDeviceContainers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		pkcs8   bool
	}{
		{"v2-pkcs8", 2, true},
		{"v2-pkcs1", 2, false},
		{"v1-pkcs8", 1, true},
		{"v1-pkcs1", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, key, clientID := makeTestWVD(t, tc.version, DeviceTypeChrome, 3, tc.pkcs8)
			dev, err := ParseDevice(raw)
			if err != nil {
				t.Fatalf("ParseDevice: %v", err)
			}
			if dev.Type != DeviceTypeChrome || dev.SecurityLevel != 3 {
				t.Errorf("type/level = %d/%d", dev.Type, dev.SecurityLevel)
			}
			if string(dev.ClientID) != string(clientID) {
				t.Errorf("ClientID = %x, want %x", dev.ClientID, clientID)
			}
			if dev.PrivateKey == nil || dev.PrivateKey.N.Cmp(key.N) != 0 || dev.PrivateKey.D.Cmp(key.D) != 0 {
				t.Error("private key does not match the generated key")
			}
		})
	}
}

func TestParseDeviceLegacyProtobuf(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pk := x509.MarshalPKCS1PrivateKey(key)
	clientID := []byte{0x0a, 0x03, 'a', 'b', 'c'}

	var msg pbEncoder
	msg.bytesField(1, clientID) // client_id
	msg.bytesField(2, pk)       // private_key
	msg.varintField(3, uint64(DeviceTypeAndroid))
	msg.varintField(4, 3)

	dev, err := ParseDevice(msg.buf)
	if err != nil {
		t.Fatalf("ParseDevice(legacy proto): %v", err)
	}
	if dev.Type != DeviceTypeAndroid || dev.SecurityLevel != 3 {
		t.Errorf("type/level = %d/%d", dev.Type, dev.SecurityLevel)
	}
	if string(dev.ClientID) != string(clientID) {
		t.Errorf("ClientID = %x", dev.ClientID)
	}
	if dev.PrivateKey.N.Cmp(key.N) != 0 {
		t.Error("private key mismatch")
	}
}

func TestParseDevicePKCS8(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var msg pbEncoder
	msg.bytesField(1, []byte{1, 2, 3})
	msg.bytesField(2, der)
	dev, err := ParseDevice(msg.buf)
	if err != nil {
		t.Fatalf("ParseDevice: %v", err)
	}
	if dev.PrivateKey.N.Cmp(key.N) != 0 {
		t.Error("PKCS#8 private key mismatch")
	}
}

func TestParseDeviceErrors(t *testing.T) {
	good, _, _ := makeTestWVD(t, 2, DeviceTypeAndroid, 3, true)
	cases := map[string][]byte{
		"empty":            nil,
		"garbage":          []byte("not a device file at all"),
		"bad wvd version":  append([]byte("WVD\x09"), good[4:]...),
		"truncated header": good[:6],
		"truncated key":    good[:20],
		"truncated client": good[:len(good)-5],
		"legacy no key":    (&pbEncoder{}).buf,
	}
	for name, raw := range cases {
		if _, err := ParseDevice(raw); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// A WVD container with an empty private key blob.
	empty := []byte("WVD\x02\x02\x03\x00\x00\x00")
	empty = append(empty, 0x00, 0x02, 0x01, 0x02)
	if _, err := ParseDevice(empty); err == nil {
		t.Error("empty private key: expected an error")
	}
	// WVD container holding a non-RSA (EC) PKCS#8 key.
	if _, err := ParseDevice([]byte("WVD\x02\x02\x03\x00\x00\x08\x30\x06\x02\x01\x00\x00\x02\x02\x08")); err == nil {
		t.Error("bad key blob: expected an error")
	}
}
