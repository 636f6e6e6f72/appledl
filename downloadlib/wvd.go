package downloadlib

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

// Widevine L3 device types as stored in a pywidevine .wvd file.
const (
	DeviceTypeChrome  byte = 1
	DeviceTypeAndroid byte = 2
)

// Device is a Widevine L3 CDM: a client id blob and the RSA key that signs
// license requests. It is not tied to an Apple ID or to any service.
type Device struct {
	// ClientID is the serialized Widevine ClientIdentification protobuf.
	ClientID []byte
	// PrivateKey is the device RSA key (PKCS#8 or PKCS#1 in the file).
	PrivateKey *rsa.PrivateKey
	// Type is DeviceTypeChrome or DeviceTypeAndroid (0 if unknown).
	Type byte
	// SecurityLevel is 3 for an L3 device.
	SecurityLevel byte
}

// LoadDevice reads a pywidevine .wvd device file.
func LoadDevice(path string) (*Device, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("widevine device: %w", err)
	}
	dev, err := ParseDevice(data)
	if err != nil {
		return nil, fmt.Errorf("widevine device %s: %w", path, err)
	}
	return dev, nil
}

// ParseDevice parses the contents of a .wvd file.
//
// Two layouts are understood:
//
//   - The pywidevine v1/v2 container, which starts with the magic "WVD":
//     version(1) type(1) security_level(1) flags(1) private_key_len(2, BE)
//     private_key client_id_len(2, BE) client_id [v1 only: vmp_len(2) vmp].
//   - The older protobuf layout: field 1 client_id, field 2 private_key,
//     field 3 type, field 4 security_level.
func ParseDevice(data []byte) (*Device, error) {
	if len(data) >= 8 && string(data[:3]) == "WVD" {
		return parseWVDContainer(data)
	}
	return parseWVDProto(data)
}

func parseWVDContainer(data []byte) (*Device, error) {
	version := data[3]
	if version != 1 && version != 2 {
		return nil, fmt.Errorf("unsupported WVD version %d", version)
	}
	dev := &Device{Type: data[4], SecurityLevel: data[5]}
	// data[6] is a reserved flags byte.
	off := 7
	readBlob := func(what string) ([]byte, error) {
		if len(data)-off < 2 {
			return nil, fmt.Errorf("truncated %s length", what)
		}
		n := int(binary.BigEndian.Uint16(data[off : off+2]))
		off += 2
		if len(data)-off < n {
			return nil, fmt.Errorf("truncated %s: want %d bytes, %d remain", what, n, len(data)-off)
		}
		b := data[off : off+n]
		off += n
		return b, nil
	}
	pk, err := readBlob("private key")
	if err != nil {
		return nil, err
	}
	clientID, err := readBlob("client id")
	if err != nil {
		return nil, err
	}
	// Version 1 carries a trailing VMP blob which is not needed here.
	if len(pk) == 0 || len(clientID) == 0 {
		return nil, errors.New("device is missing its private key or client id")
	}
	key, err := parseRSAPrivateKey(pk)
	if err != nil {
		return nil, err
	}
	dev.PrivateKey = key
	dev.ClientID = append([]byte(nil), clientID...)
	return dev, nil
}

func parseWVDProto(data []byte) (*Device, error) {
	fields, err := parseProto(data)
	if err != nil {
		return nil, fmt.Errorf("not a WVD container or protobuf device: %w", err)
	}
	dev := &Device{ClientID: firstBytes(fields, 1)}
	pk := firstBytes(fields, 2)
	if t, ok := firstVarint(fields, 3); ok {
		dev.Type = byte(t)
	}
	if l, ok := firstVarint(fields, 4); ok {
		dev.SecurityLevel = byte(l)
	}
	if len(pk) == 0 || len(dev.ClientID) == 0 {
		return nil, errors.New("not a WVD file: missing private key (field 2) or client id (field 1)")
	}
	key, err := parseRSAPrivateKey(pk)
	if err != nil {
		return nil, err
	}
	dev.PrivateKey = key
	dev.ClientID = append([]byte(nil), dev.ClientID...)
	return dev, nil
}

// parseRSAPrivateKey accepts PKCS#8 and PKCS#1 DER, the two encodings
// pywidevine writes into a device file.
func parseRSAPrivateKey(der []byte) (*rsa.PrivateKey, error) {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("private key is not an RSA key")
		}
		return rk, nil
	}
	if rk, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return rk, nil
	}
	return nil, errors.New("private key is neither PKCS#8 nor PKCS#1 RSA")
}
