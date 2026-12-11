//go:build windows

package config

import (
	"encoding/base64"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SealPassword encrypts the password for the current Windows user with DPAPI, as base64 (spec §6a.4).
func SealPassword(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	out, err := dpapi([]byte(plain), true)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out), nil
}

// OpenPassword is SealPassword's inverse; it fails for another user's or another PC's file.
func OpenPassword(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	in, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	if len(in) == 0 {
		return "", nil
	}
	out, err := dpapi(in, false)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func dpapi(in []byte, protect bool) ([]byte, error) {
	blob := windows.DataBlob{Size: uint32(len(in)), Data: &in[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&blob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&blob, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
