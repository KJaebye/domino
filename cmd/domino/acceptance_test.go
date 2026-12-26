// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type sandboxCLI struct {
	path, home string
	t          *testing.T
}

func isolatedCLI(t *testing.T) sandboxCLI {
	path := os.Getenv("DOMINO_TEST_CLI")
	if path == "" {
		t.Skip("run make verify to exercise a standalone binary")
	}
	return sandboxCLI{path, t.TempDir(), t}
}
func (s sandboxCLI) invoke(input string, expect int, args ...string) []byte {
	s.t.Helper()
	cmd := exec.Command(s.path, args...)
	cmd.Dir = s.home
	cmd.Env = []string{"HOME=" + s.home, "PATH=/nonexistent", "DOMINO_NO_UPDATE_CHECK=1", "LANG=C", "TERM=dumb"}
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != expect {
		s.t.Fatalf("command %v: %v, stderr: %s, stdout: %.140s", args, err, stderr.String(), stdout.String())
	}
	return stdout.Bytes()
}
func (s sandboxCLI) json(input string, expect int, args ...string) object {
	s.t.Helper()
	b := s.invoke(input, expect, args...)
	var result object
	if err := json.Unmarshal(b, &result); err != nil {
		s.t.Fatalf("%v invalid JSON response: %.160s", args, b)
	}
	return result
}
func TestStandaloneCommands(t *testing.T) {
	c := isolatedCLI(t)
	for _, lang := range []string{"zh", "en"} {
		t.Run(lang, func(t *testing.T) {
			c.t = t
			for _, command := range names(syntax().Commands) {
				t.Run(command, func(t *testing.T) {
					c.t = t
					b := c.invoke("", 0, "--lang", lang, command, "--help")
					if !bytes.Contains(b, []byte("domino")) {
						t.Fatal("missing command usage")
					}
				})
			}
		})
	}
	c.t = t
	if got := strings.TrimSpace(string(c.invoke("", 0, "--version"))); got != version {
		t.Fatal("version mismatch")
	}
	c.invoke("", 0)
	c.invoke("", 0, "lang", "zh")
	c.invoke("", 0, "completion", "bash")
	c.invoke("", 0, "completion", "zsh")
	if got := string(c.invoke("", 0, "completion", "--query", "--", "st")); got != "values\nstart\nstatus\nstop\n" {
		t.Fatal(got)
	}
	c.invoke("", 0, "env", "--unset")
	c.invoke("", 0, "add", "临时 配置", "--url", "https://example.org/source?token=secret-data")
	data := c.invoke("", 0, "list", "--json")
	if bytes.Contains(data, []byte("secret-data")) {
		t.Fatal("subscription leaked")
	}
	c.invoke("", 0, "rename", "临时 配置", "next")
	c.invoke("", 0, "set-url", "next", "--url", "https://example.org/new")
	c.invoke("", 0, "remove", "next")
	c.invoke("", 0, "upgrade", "auto", "on")
	c.invoke("", 0, "upgrade", "auto", "off")
	c.invoke("", 0, "shell", "status", "--json")
	c.invoke("", 0, "tun", "status", "--json")
	c.invoke("", 0, "rules", "--custom", "--json")
}
func TestAgentTransactions(t *testing.T) {
	c := isolatedCLI(t)
	data := c.json("", 0, "--output=json", "capabilities")
	if len(sequence(mapping(data["data"])["operations"])) != len(protocolInfo().Operations) {
		t.Fatal("capability mismatch")
	}
	c.json("", 2, "--output=json", "--protocol-version", "2", "capabilities")
	c.json(`{"lines":0}`, 2, "--input", "-", "call", "logs.read")
	input := `{"name":"first","url":"https://example.org/private?token=sensitive-value"}`
	c.json(input, 0, "--input", "-", "--dry-run", "call", "configs.add")
	c.json(input, 2, "--input", "-", "--dry-run", "--request-id", "invalid", "call", "configs.add")
	c.json(`{"name":"unknown"}`, 3, "--input", "-", "--dry-run", "call", "configs.remove")
	if entries, err := os.ReadDir(c.home); err != nil || len(entries) != 0 {
		t.Fatal("dry run wrote files")
	}
	args := []string{"--input", "-", "--request-id", "fixed", "call", "configs.add"}
	first := c.json(input, 0, args...)
	again := c.json(input, 0, args...)
	if again["replayed"] != true || again["operation_id"] != first["operation_id"] {
		t.Fatal("duplicate operation not replayed")
	}
	c.json(strings.Replace(input, "first", "other", 1), 6, args...)
	c.json("", 6, "--output=json", "--if-revision", strings.Repeat("0", 64), "remove", "first")
	listed := c.json("", 0, "--output=json", "list")
	items := sequence(mapping(listed["data"])["configs"])
	if len(items) != 1 || mapping(items[0])["id"] == nil {
		t.Fatal("profile identifier missing")
	}
	record := c.invoke(`{"request_id":"fixed"}`, 0, "--input", "-", "call", "operations.get")
	if bytes.Contains(record, []byte("sensitive-value")) {
		t.Fatal("URL in operation history")
	}
}
func TestNativeShellLoader(t *testing.T) {
	c := isolatedCLI(t)
	a := newApp(c.home)
	root := filepath.Dir(a.data)
	bin := filepath.Join(root, "cli/domino")
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(c.path, bin); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if err = saveJSON(filepath.Join(a.data, "config.json"), object{"mixed-port": port}); err != nil {
		t.Fatal(err)
	}
	loader, _ := assets.ReadFile("assets/proxy.env")
	env := filepath.Join(a.prefs, "proxy.env")
	if err = save(env, loader); err != nil {
		t.Fatal(err)
	}
	c.invoke("", 0, "shell", "on")
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		t.Run(filepath.Base(shell), func(t *testing.T) {
			script := `export http_proxy='manual setting'
. "$HOME/.config/domino/proxy.env"
test "$http_proxy" = 'manual setting' || exit 2
test "$https_proxy" = "http://127.0.0.1:$PORT" || exit 3
_domino_shell_sync on
test "$http_proxy" = "http://127.0.0.1:$PORT" || exit 4
"$HOME/.local/share/domino/cli/domino" shell off >/dev/null
_domino_shell_sync off
test "$http_proxy" = 'manual setting' || exit 5
test -z "$https_proxy" || exit 6`
			c.invoke("", 0, "shell", "on")
			cmd := exec.Command(shell, "-c", script)
			cmd.Env = []string{"HOME=" + c.home, "PATH=/nonexistent", "DOMINO_NO_UPDATE_CHECK=1", fmt.Sprintf("PORT=%d", port)}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}
