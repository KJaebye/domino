// SPDX-License-Identifier: GPL-3.0-only
// Keep the signed macOS application alive while its Mihomo child runs.
// This program intentionally has no dependency on the management CLI.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

func main() { os.Exit(supervisor(os.Args[1:])) }
func supervisor(args []string) int {
	if len(args) < 1 || !filepath.IsAbs(args[0]) {
		return 64
	}
	child := exec.Command(args[0], args[1:]...)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 71
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	for {
		select {
		case sig := <-signals:
			child.Process.Signal(sig)
		case err := <-done:
			if err == nil {
				return 0
			}
			if exit, ok := err.(*exec.ExitError); ok {
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					return 128 + int(status.Signal())
				}
				return exit.ExitCode()
			}
			return 71
		}
	}
}
