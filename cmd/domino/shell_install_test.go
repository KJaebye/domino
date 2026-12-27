// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func installShellFixture(t *testing.T, a *app, platform string) {
	t.Helper()
	changes, err := a.integrationFor(platform, false)
	if err != nil {
		t.Fatal(err)
	}
	for path, body := range changes {
		if err = writePreserve(path, body); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShellStartupScope(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			a := newApp(t.TempDir())
			selected, other := ".zshrc", ".bashrc"
			if platform == "linux" {
				selected, other = other, selected
			}
			path := func(name string) string { return filepath.Join(a.home, name) }
			check := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			readText := func(name string) string { b, e := os.ReadFile(path(name)); check(e); return string(b) }
			check(os.WriteFile(path(selected), []byte("# user\n"), 0640))
			untouched := "# other\n" + beginBlock + "\nexport KEEP=1\n" + endBlock + "\n"
			check(os.WriteFile(path(other), []byte(untouched), 0640))
			installShellFixture(t, a, platform)
			before := readText(selected)
			if !strings.Contains(before, "proxy.env") || !strings.HasSuffix(before, "# user\n") {
				t.Fatal("startup file overwritten")
			}
			installShellFixture(t, a, platform)
			if readText(other) != untouched || before != readText(selected) {
				t.Fatal("changed unrelated shell or repeated installation")
			}
			for _, name := range []string{selected, other} {
				info, e := os.Stat(path(name))
				check(e)
				if info.Mode().Perm() != 0640 {
					t.Fatal("permissions changed")
				}
			}
			info, e := os.Stat(path(vscodeSetup))
			if platform == "linux" {
				check(e)
				if info.Mode().Perm() != 0700 || !strings.HasPrefix(readText(vscodeSetup), "#!/bin/sh\n"+beginBlock) {
					t.Fatal("invalid VS Code startup hook")
				}
			} else if !os.IsNotExist(e) {
				t.Fatal("unexpected Linux hook")
			}
			check(os.Remove(path(other)))
			check(os.Symlink(path(selected), path(other)))
			installShellFixture(t, a, platform)
			check(os.WriteFile(path(selected), []byte(before+before), 0640))
			if _, err := a.integrationFor(platform, false); err == nil {
				t.Fatal("accepted duplicate markers")
			}
		})
	}
}

func TestFreshShellCompletion(t *testing.T) {
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			cli := isolatedCLI(t)
			path, e := exec.LookPath(shell)
			if e != nil {
				t.Skip("requires " + shell)
			}
			platform, rc := "linux", ".bashrc"
			flags := []string{"--noprofile", "-i"}
			if shell == "zsh" {
				platform, rc = "darwin", ".zshrc"
				flags = []string{"-di"}
			}
			a := newApp(cli.home)
			root := filepath.Dir(a.data)
			check := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			check(os.MkdirAll(filepath.Join(root, "cli"), 0700))
			check(os.Symlink(cli.path, filepath.Join(root, "cli/domino")))
			check(save(filepath.Join(root, "cli/completion."+shell), cli.invoke("", 0, "completion", shell)))
			check(save(filepath.Join(a.home, rc), []byte("export DOMINO_READY=preserved\nPS1=DOMINO_PROMPT\n")))
			node := "[HY2]美国 BGP002 O'Reilly $(touch SHOULD_NOT_EXIST)"
			check(saveJSON(filepath.Join(a.data, "config.json"), object{"proxies": []object{{"name": node}}}))
			// Route only completion requests to the real Go binary. Record the
			// expanded command instead of letting the shell change a profile.
			bin := filepath.Join(a.home, ".local/bin/domino")
			check(save(bin, []byte("#!/bin/sh\nif [ \"$1\" = completion ]; then exec \"$HOME/.local/share/domino/cli/domino\" \"$@\"; fi\nprintf '%s\\n' \"$@\" > \"$HOME/record\"\nprintf '\\nRECORDED\\n'\n")))
			check(os.Chmod(bin, 0700))
			for _, prefix := range []string{"sw", "select "} {
				installShellFixture(t, a, platform)
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, path, flags...)
				cmd.Dir = a.home
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
				cmd.Env = []string{"HOME=" + a.home, "ZDOTDIR=" + a.home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8", "SHELL_SESSION_DID_INIT=1", "TERM=xterm-256color", "DOMINO_NO_UPDATE_CHECK=1"}
				send, expect, master := startTerminal(t, cmd)
				expect("DOMINO_PROMPT")
				send("printf '\\nREADY:%s\\n' \"$DOMINO_READY\"\n")
				expect("\r\nREADY:preserved\r\n")
				expect("DOMINO_PROMPT")
				send("domino " + prefix + "\t\n")
				expect("\r\nRECORDED\r\n")
				got, e := os.ReadFile(filepath.Join(a.home, "record"))
				check(e)
				want := "switch\n"
				if prefix != "sw" {
					want = "select\n" + node + "\n"
				}
				if string(got) != want {
					t.Fatalf("got %q want %q", got, want)
				}
				if _, e = os.Stat(filepath.Join(a.home, "SHOULD_NOT_EXIST")); !os.IsNotExist(e) {
					t.Fatal("shell evaluated node name")
				}
				expect("DOMINO_PROMPT")
				send("printf '\\nCLOSING\\n'; exit 0\r")
				expect("\r\nCLOSING\r\n")
				io.Copy(io.Discard, master)
				check(cmd.Wait())
			}
		})
	}
}
