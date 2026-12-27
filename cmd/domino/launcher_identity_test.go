// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"debug/macho"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLauncherIdentity(t *testing.T) {
	if _, e := launchers.ReadFile("launcherdata/arm64.gz"); e != nil && os.Getenv("DOMINO_TEST_CLI") == "" {
		t.Skip("run make launchers to build macOS fixtures")
	}
	readID := func(path string) []byte {
		t.Helper()
		if e := verifyLauncherUUID(path); e != nil {
			t.Fatal(e)
		}
		file, e := macho.Open(path)
		if e != nil {
			t.Fatal(e)
		}
		defer file.Close()
		value, e := launcherUUID(file)
		if e != nil {
			t.Fatal(e)
		}
		return append([]byte(nil), value...)
	}
	for _, arch := range []string{"arm64", "amd64"} {
		t.Run(arch, func(t *testing.T) {
			build := func(identity string) []byte {
				path := filepath.Join(t.TempDir(), "Domino")
				if e := writeLauncher(path, arch, identity); e != nil {
					t.Fatal(e)
				}
				if e := checkArch(path, "darwin", arch); e != nil {
					t.Fatal(e)
				}
				return readID(path)
			}
			id := build(appID)
			if !bytes.Equal(id, build(appID)) || bytes.Equal(id, build(appID+".test")) {
				t.Fatal("unstable or shared identity")
			}
		})
	}
	if runtime.GOOS != "darwin" {
		return
	}
	var previous []byte
	for _, cli := range []string{"first", "changed CLI"} {
		root := t.TempDir()
		if err := save(filepath.Join(root, "cli/domino"), []byte(cli)); err != nil {
			t.Fatal(err)
		}
		if e := makeApp(root); e != nil {
			t.Fatal(e)
		}
		binary := filepath.Join(root, "Domino.app/Contents/MacOS/Domino")
		if _, e := os.Stat(filepath.Join(root, "mihomo")); !os.IsNotExist(e) {
			t.Fatal("launcher build touched the core")
		}
		id := readID(binary)
		if out, e := exec.Command("/usr/bin/otool", "-l", binary).Output(); e != nil || bytes.Count(out, []byte("cmd LC_UUID")) != 1 {
			t.Fatal("missing or duplicate LC_UUID")
		}
		signed, e := os.ReadFile(binary)
		if e != nil {
			t.Fatal(e)
		}
		if previous != nil && !bytes.Equal(previous, signed) {
			t.Fatalf("CLI-only update changed signed launcher %x", id)
		}
		previous = signed
	}
}
