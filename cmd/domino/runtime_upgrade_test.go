// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimeMigration(t *testing.T) {
	for _, existing := range []bool{false, true} {
		c := isolatedCLI(t)
		a := newApp(c.home)
		root := filepath.Dir(a.data)
		loader := filepath.Join(a.prefs, "proxy.env")
		launcher := filepath.Join(a.home, ".local/bin/domino")
		legacy := filepath.Join(root, "cli/domino_cli.py")
		manifest := filepath.Join(root, "manifest.json")
		untouched := map[string]string{
			filepath.Join(a.data, "config.json"):               `{"proxies":[{"name":"保留节点"}]}`,
			filepath.Join(a.prefs, "subscriptions/index.json"): `{"items":[{"id":"fixture"}]}`,
			filepath.Join(root, "shell-policy.json"):           `{"version":1,"enabled":false}`,
			filepath.Join(root, "selections.json"):             `{"group":"node"}`,
			filepath.Join(root, "mihomo"):                      "core",
			filepath.Join(a.data, "geoip.dat"):                 "geo",
		}
		for p, v := range untouched {
			if err := save(p, []byte(v)); err != nil {
				t.Fatal(err)
			}
		}
		for p, v := range map[string]string{
			manifest: `{"cli_version":"1.3.3","deployment_method":"independent","proxy_port":23456}`,
			legacy:   "raise RuntimeError('must not execute legacy code')",
			loader:   "# Managed by Domino shell integration v1\n# domino_shell.py\n",
		} {
			if err := save(p, []byte(v)); err != nil {
				t.Fatal(err)
			}
		}
		if existing {
			if err := save(launcher, []byte("#!/usr/bin/env python3\n# Managed by Domino CLI\nimport domino_cli\n")); err != nil {
				t.Fatal(err)
			}
		}
		c.invoke("", 0, "upgrade")
		if _, err := os.Stat(legacy); !os.IsNotExist(err) {
			t.Fatal("legacy CLI still present")
		}
		t.Setenv("HOME", c.home)
		if got, ok := runtimeVersion(launcher); !ok || strings.TrimSpace(got) != version {
			t.Fatal(got)
		}
		if b, e := os.ReadFile(loader); e != nil || !strings.Contains(string(b), "cli/domino") || strings.Contains(string(b), "domino_shell.py") {
			t.Fatal("shell helper not migrated")
		}
		var meta record
		h, e := fileHash(c.path)
		if e != nil || read(manifest, &meta) != nil || meta.text("cli_sha256") != h || meta.text("cli_version") != version || string(meta["proxy_port"]) != "23456" {
			t.Fatal("incorrect runtime manifest")
		}
		if changed, err := a.syncRuntime(c.path); err != nil || changed {
			t.Fatal("not idempotent", err)
		}
		for p, v := range untouched {
			if b, e := os.ReadFile(p); e != nil || string(b) != v {
				t.Fatal("modified", p)
			}
		}
	}
}

func TestRuntimeRollback(t *testing.T) {
	base := t.TempDir()
	cli, next := filepath.Join(base, "cli"), filepath.Join(base, "next")
	launcher := filepath.Join(base, "domino")
	manifest := filepath.Join(base, "manifest.json")
	old := filepath.Join(cli, "domino_cli.py")
	fresh := filepath.Join(next, "domino")
	for _, p := range []string{launcher, manifest, old, fresh} {
		if e := save(p, []byte("original")); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.Chmod(launcher, 0700); e != nil {
		t.Fatal(e)
	}
	failure := errors.New("version mismatch")
	err := replaceCLI(cli, next, changes{launcher: nil, manifest: []byte("changed")}, func() error {
		if _, e := os.Stat(filepath.Join(cli, "domino")); e != nil {
			return e
		}
		return failure
	})
	if err != failure {
		t.Fatal(err)
	}
	for _, p := range []string{old, launcher, manifest} {
		if b, e := os.ReadFile(p); e != nil || string(b) != "original" {
			t.Fatal("rollback failed", p)
		}
	}
	if st, e := os.Stat(launcher); e != nil || st.Mode().Perm() != 0700 {
		t.Fatal("launcher mode lost")
	}
}

func TestRuntimeRejectUnsafe(t *testing.T) {
	for _, kind := range []string{"newer", "foreign", "link", "nonmanaged loader"} {
		t.Run(kind, func(t *testing.T) {
			a := newApp(t.TempDir())
			root := filepath.Dir(a.data)
			launcher := filepath.Join(a.home, ".local/bin/domino")
			old := "1.3.3"
			if kind == "newer" {
				old = "99.0.0"
			}
			if err := saveJSON(filepath.Join(root, "manifest.json"), object{"cli_version": old}); err != nil {
				t.Fatal(err)
			}
			if err := save(filepath.Join(root, "cli/domino_cli.py"), []byte("legacy")); err != nil {
				t.Fatal(err)
			}
			if err := save(a.runtimePath(), []byte("original")); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "foreign":
				if err := save(launcher, []byte("other")); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err := os.MkdirAll(filepath.Dir(launcher), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(a.runtimePath(), launcher); err != nil {
					t.Fatal(err)
				}
			case "nonmanaged loader":
				if err := save(filepath.Join(a.prefs, "proxy.env"), []byte("custom")); err != nil {
					t.Fatal(err)
				}
			}
			path, err := runningCLI()
			if err != nil {
				t.Fatal(err)
			}
			if changed, e := a.syncRuntime(path); e == nil || changed {
				t.Fatal("unsafe update")
			}
			if b, e := os.ReadFile(a.runtimePath()); e != nil || string(b) != "original" {
				t.Fatal("changed existing runtime")
			}
		})
	}
}

func TestRuntimeReleaseIntegrity(t *testing.T) {
	a := newApp(t.TempDir())
	payload := []byte("changed")
	reply := strings.TrimSuffix(nextRelease, "}") + `,"assets":[{"name":"domino-runtime-99.0.0.tar.gz","size":7,"digest":"sha256:` + digest([]byte("trusted")) + `"}]}`
	release, err := githubOnly(releaseReply(t, reply))[0].fetch(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	fetch := func(url string, route downloadRoute, d time.Duration, n int64) ([]byte, http.Header, error) {
		calls++
		if url != "https://github.com/KJaebye/domino/releases/download/v99.0.0/domino-runtime-99.0.0.tar.gz" {
			t.Fatal(url)
		}
		return payload, nil, nil
	}
	if e := a.installRuntimeRelease(release, fetch); e == nil || !strings.Contains(e.Error(), "checksum") {
		t.Fatal(e)
	}
	release.Assets = append(release.Assets, release.Assets...)
	if a.installRuntimeRelease(release, fetch) == nil {
		t.Fatal("duplicate accepted")
	}
	release.Assets = nil
	if a.installRuntimeRelease(release, fetch) == nil || calls != 1 {
		t.Fatal("missing asset accepted")
	}
}

func TestRemoteLegacyUpgrade(t *testing.T) {
	for _, args := range [][]string{{"fixture@192.0.2.2"}, {"fixture@192.0.2.2", "upgrade", "--batch"}} {
		c := isolatedCLI(t)
		home := t.TempDir()
		bin := t.TempDir()
		stub := `#!/bin/sh
for arg do script=$arg; done
export HOME="$FIXTURE_HOME"
cd "$HOME" || exit 1
echo "fixture banner"
exec /bin/sh -c "$script"
`
		if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(stub), 0700); err != nil {
			t.Fatal(err)
		}
		a := newApp(home)
		root := filepath.Dir(a.data)
		if e := saveJSON(filepath.Join(root, "manifest.json"), object{"cli_version": "1.3.3"}); e != nil {
			t.Fatal(e)
		}
		if e := save(filepath.Join(root, "cli/domino_cli.py"), []byte("# legacy")); e != nil {
			t.Fatal(e)
		}
		cmd := exec.Command(c.path, args...)
		cmd.Env = []string{"HOME=" + c.home, "FIXTURE_HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "DOMINO_NO_UPDATE_CHECK=1"}
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
		if v, ok := runtimeVersion(a.runtimePath()); !ok || strings.TrimSpace(v) != version {
			t.Fatal("target did not migrate")
		}
		if files, _ := filepath.Glob(filepath.Join(home, ".domino-apply-*")); len(files) != 0 {
			t.Fatal("staging files left behind")
		}
		if _, err := os.Stat(newApp(c.home).runtimePath()); !os.IsNotExist(err) {
			t.Fatal("sender was modified")
		}
	}
}
