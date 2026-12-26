// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// The opt-in macOS fixture uses a fixed system executable as the listener.
// This lets us vary the app under test without also changing the binary
// accepting the connection. Bind a single private address owned by this Mac.
func privateFixture(t *testing.T, addr, id string) string {
	t.Helper()
	ip := net.ParseIP(addr)
	if ip == nil || ip.To4() == nil || !ip.IsPrivate() {
		t.Fatal("expected this Mac's private IPv4 address")
	}
	l, e := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip})
	if e != nil {
		t.Fatal("cannot bind requested local address")
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	server := exec.CommandContext(ctx, "/usr/bin/nc", "-n", "-4", "-k", "-l", addr, port)
	in, e := server.StdinPipe()
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	out, e := server.StdoutPipe()
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	if e = server.Start(); e != nil {
		cancel()
		t.Fatal(e)
	}
	var accepted atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(out)
		valid := false
		first := true
		for scanner.Scan() {
			line := scanner.Text()
			if first {
				valid = line == "GET /"+id+" HTTP/1.1"
				first = false
			}
			if line != "" {
				continue
			}
			status := "404 Not Found"
			if valid {
				status = "204 No Content"
				accepted.Add(1)
			}
			if _, err := io.WriteString(in, "HTTP/1.1 "+status+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"); err != nil {
				return
			}
			first = true
		}
	}()
	t.Cleanup(func() {
		cancel()
		in.Close()
		<-done
		server.Wait()
		if !t.Failed() && accepted.Load() != 4 {
			t.Errorf("expected four distinct requests, received %d", accepted.Load())
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", fmt.Sprint(server.Process.Pid), "-iTCP:"+port, "-sTCP:LISTEN").Run() == nil {
			return "http://" + net.JoinHostPort(addr, port) + "/" + id
		}
		select {
		case <-done:
			t.Fatal("fixture exited before listening")
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatal("fixture did not start")
	return ""
}
