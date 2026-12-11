//go:build windows

package icue

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

const pipeName = `\\.\pipe\corsair_automation_sdk`

// dial opens iCUE's pipe as its other clients do, with no rights beyond the user's. It is overlapped, so the
// runtime's poller reads it while the session writes, and closing it ends a read in progress. The server may
// learn who the client is, but not act as them (SECURITY_IDENTIFICATION).
func dial() (io.ReadWriteCloser, error) {
	name, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	switch {
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return nil, ErrNotRunning
	case errors.Is(err, windows.ERROR_PIPE_BUSY):
		return nil, errors.New("iCUE's pipe is busy")
	case err != nil:
		return nil, fmt.Errorf("iCUE's pipe: %w", err)
	}
	return os.NewFile(uintptr(h), pipeName), nil
}

// gone: the pipe ended because iCUE closed it or quit.
func gone(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, windows.ERROR_NO_DATA)
}
