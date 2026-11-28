package main

import (
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

type terminalKeyReader struct {
	*os.File
}

func (r terminalKeyReader) Name() string {
	if runtime.GOOS == "darwin" && r.Fd() < unix.FD_SETSIZE {
		input, inputErr := r.Stat()
		tty, ttyErr := os.Stat("/dev/tty")
		// cancelreader needs the device name to avoid kqueue on redirected /dev/tty.
		if inputErr == nil && ttyErr == nil && os.SameFile(input, tty) {
			return "/dev/tty"
		}
	}
	return r.File.Name()
}

func (r terminalKeyReader) Read(buf []byte) (int, error) {
	n, err := r.File.Read(buf)
	if err != nil {
		return n, err
	}
	// Bubble Tea treats short reads as key boundaries, even inside an arrow sequence.
	limit := min(len(buf), n+2)
	for n < limit && incompleteNavigationKey(buf[:n]) {
		if !r.waitForKeyBytes() {
			break
		}
		count, err := r.File.Read(buf[n : n+1])
		n += count
		if count == 0 || err != nil {
			break
		}
	}
	return n, nil
}

func (r terminalKeyReader) waitForKeyBytes() bool {
	fd := int(r.Fd())
	if runtime.GOOS == "darwin" && fd >= 0 && fd < unix.FD_SETSIZE && r.Name() == "/dev/tty" {
		var readable unix.FdSet
		readable.Set(fd)
		timeout := unix.Timeval{Usec: 50_000}
		n, err := unix.Select(fd+1, &readable, nil, nil, &timeout)
		return err == nil && n > 0
	}
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	_, err := unix.Poll(poll, 50)
	return err == nil && poll[0].Revents&unix.POLLIN != 0
}

func incompleteNavigationKey(buf []byte) bool {
	n := len(buf)
	return n > 0 && buf[n-1] == 0x1b ||
		n > 1 && buf[n-2] == 0x1b && (buf[n-1] == '[' || buf[n-1] == 'O')
}
