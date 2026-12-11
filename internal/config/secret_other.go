//go:build !windows

package config

// SealPassword keeps the password as it is: only Windows has DPAPI, and the app runs on Windows (spec §6a.4).
func SealPassword(plain string) (string, error) { return plain, nil }

// OpenPassword is SealPassword's inverse.
func OpenPassword(sealed string) (string, error) { return sealed, nil }
