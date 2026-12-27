// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRejectInvalidPlatformManifest(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "domino")
	if set, e := readPlatformSet(primary, "linux-arm64"); set != nil || e != nil {
		t.Fatal("standalone CLI should not require targets")
	}
	dir := filepath.Join(root, "domino-targets")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	index := filepath.Join(dir, "SHA256SUMS")
	for _, value := range []string{"", "malformed", strings.Repeat("0", 64) + "  domino-../../bad\n", strings.Repeat(strings.Repeat("0", 64)+"  domino-linux-arm64\n", 4), strings.Repeat("x", 1025)} {
		if e := save(index, []byte(value)); e != nil {
			t.Fatal(e)
		}
		if _, e := readPlatformSet(primary, "linux-arm64"); !errors.Is(e, badPlatformSet) {
			t.Fatal("invalid targets accepted")
		}
	}
	if e := os.Remove(index); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(root, "other"), index); e != nil {
		t.Fatal(e)
	}
	if _, e := readPlatformSet(primary, "linux-arm64"); !errors.Is(e, badPlatformSet) {
		t.Fatal("symlinked index accepted")
	}
	if e := cliBinary(primary, "linux", "../../other", true); !errors.Is(e, errUsage) {
		t.Fatal("invalid architecture accepted")
	}
}
