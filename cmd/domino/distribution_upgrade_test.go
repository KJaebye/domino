// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWheelUpgradeOwnership(t *testing.T) {
	prefix := t.TempDir()
	if e := os.WriteFile(filepath.Join(prefix, "pyvenv.cfg"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	relative := "share/domino-proxy/cli/domino-targets/domino-" + runtime.GOOS + "-" + runtime.GOARCH
	path := filepath.Join(prefix, relative)
	current := "2.0.1"
	owner := false
	inspect := func(program string, args ...string) (string, bool) {
		if program == filepath.Join(prefix, "bin/domino") {
			return current, true
		}
		if program != filepath.Join(prefix, "bin/python") || !strings.HasSuffix(strings.Join(args, " "), "show -f domino-proxy") {
			t.Fatal("wrong interpreter or query")
		}
		if !owner {
			return "Location: /elsewhere\n  " + relative, true
		}
		return "Location: " + prefix + "/lib/python3.12/site-packages\nFiles:\n  ../../../" + relative, true
	}
	calls := 0
	run := func(privileged bool, program string, args ...string) error {
		calls++
		if privileged || program != filepath.Join(prefix, "bin/python") || !strings.Contains(strings.Join(args, " "), "domino-proxy==2.0.2") {
			t.Fatal("wrong pip upgrade")
		}
		current = "2.0.2"
		return nil
	}
	if upgradePackage(path, "v2.0.2", false, inspect, run) == nil || calls != 0 {
		t.Fatal("modified unrelated environment")
	}
	owner = true
	for i := 0; i < 2; i++ {
		if e := upgradePackage(path, "v2.0.2", false, inspect, run); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 1 {
		t.Fatal("unexpected reinstall")
	}
}

func TestArchiveUpgradePreservesOtherFiles(t *testing.T) {
	root := t.TempDir()
	a := newApp(t.TempDir())
	target := "cli/domino-targets/domino-" + runtime.GOOS + "-" + runtime.GOARCH
	path := filepath.Join(root, target)
	if archiveRoot(path) != "" {
		t.Fatal("unverified installation")
	}
	for _, file := range []string{target, "bin/domino", "bin/domino-install", "LICENSE", "NOTICE", "cli/domino-targets/SHA256SUMS", "cli/domino-targets/custom"} {
		if e := save(filepath.Join(root, file), []byte("keep")); e != nil {
			t.Fatal(e)
		}
	}
	if archiveRoot(path) != root {
		t.Fatal("archive not recognized")
	}
	if e := a.replaceArchive(root, t.TempDir(), "2.0.2"); e == nil || !strings.Contains(e.Error(), "unexpected files") {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(filepath.Join(root, "cli/domino-targets/custom")); e != nil || string(b) != "keep" {
		t.Fatal("overwrote user data")
	}
}
