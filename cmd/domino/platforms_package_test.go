//go:build packagecheck

// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// Run by make package after all four archives exist. Only the current
// host executable is run. Inspect the others without emulation.
func TestPlatformPackages(t *testing.T) {
	packages := os.Getenv("DOMINO_PACKAGES")
	if !filepath.IsAbs(packages) {
		t.Fatal("DOMINO_PACKAGES must be absolute")
	}
	for i, key := range cliPlatforms {
		t.Run(key, func(t *testing.T) {
			check := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			dir := t.TempDir()
			archive := filepath.Join(packages, "domino-"+key+".tar.gz")
			check(exec.Command("tar", "-xzf", archive, "-C", dir).Run())
			primary := filepath.Join(dir, "domino")
			get := func(exe, key string) *platformSet {
				t.Helper()
				set, e := readPlatformSet(exe, key)
				check(e)
				if set == nil {
					t.Fatal("missing deployment binaries")
				}
				for _, platform := range cliPlatforms {
					check(set.check(set.path(platform), platform))
					hash, e := fileHash(filepath.Join(filepath.Dir(packages), "domino-"+platform))
					check(e)
					if set.sums[platform] != hash {
						t.Fatal("different build packaged")
					}
				}
				return set
			}
			source := get(primary, key)
			// The universal wheel, Debian package and Homebrew runtime
			// keep the executable next to the other three targets.
			universal := filepath.Join(dir, "domino-targets", "domino-"+key)
			check(copyFile(primary, universal, 0700))
			shared := get(universal, key)
			check(shared.copyTo(filepath.Join(t.TempDir(), "domino"), key, true))
			if key == runtime.GOOS+"-"+runtime.GOARCH {
				c := sandboxCLI{primary, t.TempDir(), t}
				c.invoke("", 0, "--version")
				c.invoke("", 0, "list", "--json")
			}
			installed := filepath.Join(t.TempDir(), "cli")
			check(stagePlatformSet(primary, installed, key))
			set := get(filepath.Join(installed, "domino"), key)
			next := cliPlatforms[(i+1)%len(cliPlatforms)]
			dest := filepath.Join(t.TempDir(), "cli", "domino")
			check(set.copyTo(dest, next, true))
			// Simulate bootstrapping a deployment after only cli/domino has been extracted.
			bootstrap := filepath.Join(t.TempDir(), "cli", "domino")
			check(copyFile(dest, bootstrap, 0700))
			check(stagePlatformSet(bootstrap, filepath.Dir(dest), next))
			remote := get(dest, next)
			if !reflect.DeepEqual(source.sums, remote.sums) {
				t.Fatal("lost sibling on installation")
			}
			back := filepath.Join(t.TempDir(), "domino")
			check(remote.copyTo(back, key, false))
			check(source.check(back, key))
			if _, e := os.Stat(filepath.Join(filepath.Dir(back), "domino-targets")); !os.IsNotExist(e) {
				t.Fatal("read-only command transferred unnecessary targets")
			}
			sibling := remote.path(key)
			f, e := os.OpenFile(sibling, os.O_APPEND|os.O_WRONLY, 0)
			check(e)
			_, e = f.Write([]byte("modified"))
			check(e)
			check(f.Close())
			if e = remote.copyTo(back, key, false); !errors.Is(e, badPlatformSet) {
				t.Fatal("accepted modified executable")
			}
			check(os.Remove(sibling))
			check(os.Symlink(primary, sibling))
			if e = remote.copyTo(back, key, false); !errors.Is(e, badPlatformSet) {
				t.Fatal("accepted symlinked executable")
			}
		})
	}
}
