//go:build !windows

package ha

import (
	"os"
	"os/user"
)

// sources are the host name and the user name, for the demo away from Windows.
func sources() (machine, userName string) {
	machine, _ = os.Hostname()
	if u, err := user.Current(); err == nil && u.Username != "" {
		return machine, u.Username
	}
	return machine, os.Getenv("USER")
}
