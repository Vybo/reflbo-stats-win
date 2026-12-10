//go:build windows

package ha

import (
	"os"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// sources are Windows' MachineGuid and the user's SID; the host and user names if either can't be read.
func sources() (machine, user string) {
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY); err == nil {
		machine, _, _ = k.GetStringValue("MachineGuid")
		k.Close()
	}
	if machine == "" {
		machine, _ = os.Hostname()
	}
	if tu, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		user = tu.User.Sid.String()
	}
	if user == "" {
		user = os.Getenv("USERNAME")
	}
	return machine, user
}
