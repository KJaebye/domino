// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestChildStatus(t *testing.T) {
	if supervisor([]string{"relative"}) != 64 {
		t.Fatal("relative program accepted")
	}
	if supervisor([]string{"/bin/sh", "-c", "exit 17"}) != 17 {
		t.Fatal("exit status lost")
	}
	if supervisor([]string{"/bin/sh", "-c", "kill -TERM $$"}) != 143 {
		t.Fatal("signal status lost")
	}
}

func TestForwardAndReap(t *testing.T) {
	if os.Getenv("DOMINO_LAUNCHER_FIXTURE") == "child" {
		os.Exit(supervisor([]string{"/bin/sh", "-c", `echo $$ > child.pid; exec /bin/sleep 12`}))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestForwardAndReap$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"DOMINO_LAUNCHER_FIXTURE=child"}
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	var pid int
	for pid <= 1 {
		if ctx.Err() != nil {
			t.Fatal("child did not start")
		}
		time.Sleep(15 * time.Millisecond)
		data, _ := os.ReadFile(filepath.Join(cmd.Dir, "child.pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
	}
	if e := cmd.Process.Signal(syscall.SIGTERM); e != nil {
		t.Fatal(e)
	}
	e := cmd.Wait()
	if e == nil || cmd.ProcessState.ExitCode() != 143 {
		t.Fatalf("supervisor exit status %v", e)
	}
	if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Fatal("child survived supervisor")
	}
}
