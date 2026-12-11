//go:build !windows

package icue

import (
	"errors"
	"io"
)

// dial: iCUE runs on Windows only.
func dial() (io.ReadWriteCloser, error) { return nil, ErrNotRunning }

// gone: the connection ended because the other side closed it.
func gone(err error) bool { return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) }
