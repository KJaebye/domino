// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func testTerminalName(t *testing.T, master *os.File) string {
	t.Helper()
	fd := master.Fd()
	for _, request := range []uint{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK} {
		if e := unix.IoctlSetInt(int(fd), request, 0); e != nil {
			t.Fatal(e)
		}
	}
	var path [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&path[0]))); errno != 0 {
		t.Fatal(errno)
	}
	return unix.ByteSliceToString(path[:])
}
