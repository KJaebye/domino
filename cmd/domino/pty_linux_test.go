// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func testTerminalName(t *testing.T, master *os.File) string {
	t.Helper()
	fd := int(master.Fd())
	if e := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); e != nil {
		t.Fatal(e)
	}
	n, e := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if e != nil {
		t.Fatal(e)
	}
	return fmt.Sprintf("/dev/pts/%d", n)
}
