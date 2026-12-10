package ha

import (
	"regexp"
	"testing"
)

func TestTheDeviceID(t *testing.T) {
	const guid, sid = "6f1c0a52-3b7e-4c1d-9a8f-2e5d7b9c0e41", "S-1-5-21-1004336348-1177238915-682003330-1001"
	for _, c := range []struct{ machine, user, want string }{
		{guid, sid, "61c11b68"},
		{guid, "S-1-5-21-1004336348-1177238915-682003330-1002", "29356e4b"}, // another user
		{"0b7d2e11-5a44-4f08-8c3a-91d6e2f4a7b0", sid, "887c3f33"},           // another PC
	} {
		if got := deviceID(c.machine, c.user); got != c.want {
			t.Fatalf("deviceID(%s, %s) = %s, want %s", c.machine, c.user, got, c.want)
		}
	}
	id := DeviceID()
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(id) || DeviceID() != id {
		t.Fatalf("DeviceID() = %q", id)
	}
}
