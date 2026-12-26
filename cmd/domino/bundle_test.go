// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBundleTraversal(t *testing.T) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "../outside", Typeflag: tar.TypeReg, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	if err := unpack(&b, t.TempDir()); err == nil {
		t.Fatal("accepted traversal")
	}
}
func TestNativeBundle(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("requires disposable Mihomo")
	}
	a := newApp(t.TempDir())
	root := t.TempDir()
	opts := options{"core": core}
	if err := a.prepareBundle(root, runtime.GOOS, runtime.GOARCH, opts); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "test.tar.gz")
	if err := pack(root, dest); err != nil {
		t.Fatal(err)
	}
	if err := pack(root, dest); err == nil {
		t.Fatal("overwrote bundle")
	}
	f, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe bundle")
	}
	stage := t.TempDir()
	if err = unpack(f, stage); err != nil {
		t.Fatal(err)
	}
	if err = a.stage(stage, opts); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		app := filepath.Join(stage, "Domino.app")
		if err = exec.Command("/usr/bin/codesign", "--verify", "--strict", app).Run(); err != nil {
			t.Fatal(err)
		}
		if err = checkArch(filepath.Join(app, "Contents/MacOS/Domino"), "darwin", runtime.GOARCH); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSupervisorExit(t *testing.T) {
	c := isolatedCLI(t)
	root := t.TempDir()
	path := filepath.Join(root, "Domino.app/Contents/MacOS/Domino")
	if err := copyFile(c.path, path, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		if err := copyFile(c.path, filepath.Join(root, "cli/domino"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := makeApp(root); err != nil {
			t.Fatal(err)
		}
	}
	c.path = path
	c.invoke("", 64, "relative-command")
	c.invoke("", 17, "/bin/sh", "-c", "exit 17")
	c.invoke("", 143, "/bin/sh", "-c", "kill -TERM $$")
}
