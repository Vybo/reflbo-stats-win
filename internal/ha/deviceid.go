package ha

import (
	"crypto/sha256"
	"encoding/hex"
)

// DeviceID is this PC's and this user's device id (spec §6a.2): derived each time, never stored.
func DeviceID() string { return deviceID(sources()) }

// deviceID is the first 4 bytes of SHA-256("reflbo-stats" NUL machine NUL user), in hex.
func deviceID(machine, user string) string {
	sum := sha256.Sum256([]byte("reflbo-stats\x00" + machine + "\x00" + user))
	return hex.EncodeToString(sum[:4])
}
