// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"os"
)

var errWorkspaceExit = errors.New("workspace closed")

type workspaceReader struct {
	escape func()
	clear  func()
}

func (r *workspaceReader) Read(buf []byte) (int, error) {
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			return n, err
		}
		for _, b := range buf[:n] {
			if b == 4 {
				return 0, io.EOF
			}
		}
		if n == 1 && buf[0] == 12 {
			r.clear()
			continue
		}
		if n == 1 && buf[0] == 27 {
			// Do not consume the start of an arrow or function key sequence.
			fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
			if ready, e := unix.Poll(fds, 70); e == nil && ready == 0 {
				r.escape()
				continue
			}
		}
		return n, nil
	}
}
