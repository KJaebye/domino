// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWorkspaceCommands(t *testing.T) {
	for line, want := range map[string][]string{
		"/test --node \"US A\"": {"test", "--node", "US A"}, "/delay": {"test"}, "mode rule": {"mode", "--set", "rule"}, "/log debug": {"log", "--set", "debug"}, "/q": {"exit"}, "exit": {"exit"},
		"/scan --source '配置 A.yaml'": {"scan", "--source", "配置 A.yaml"}, "/scan --all": {"scan"}, "/nodes 主 策略组": {"nodes", "--group", "主 策略组"},
		"/configs rename 'a b' c": {"rename", "a b", "c"}, "/providers rule": {"providers", "--kind", "rule"}, "/rules --list": {"rules", "--limit", "20"}, "/rules Git Lab": {"rules", "--limit", "20", "--match", "Git Lab"},
		"/doctor https://example.invalid/": {"doctor", "--url", "https://example.invalid/"}, "/connections --list": {"connections"}, "/logs": {"logs", "--lines", "30"},
		"/traffic --inline": {"traffic", "--inline"}, "/refresh": {"refresh"}, "/shell status": {"shell", "status"},
	} {
		got, e := workspaceArgs(line)
		if e != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s => %q, %v", line, got, e)
		}
	}
	for _, line := range []string{"/log-level info", "/subs", "/shell rm -rf anything", "/unknown status", "/mode foo", "/status alias", "/log info extra", "/user@machine", "/select 'missing", "/uninstall --yes", "/configs deploy alias"} {
		if _, e := workspaceArgs(line); e == nil {
			t.Errorf("accepted %q", line)
		}
	}
	if trafficRate(0.05) != "<0.1 B/s" || trafficRate(1024) != "1.0 KiB/s" {
		t.Fatal("small rate lost")
	}
}

func TestWorkspaceTerminal(t *testing.T) {
	cli := isolatedCLI(t)
	a := newApp(cli.home)
	var requests atomic.Int64
	var direct atomic.Bool
	started := make(chan struct{}, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/configs":
			if r.Method == "PATCH" {
				var update object
				if json.NewDecoder(r.Body).Decode(&update) != nil || update["mode"] != "direct" {
					w.WriteHeader(400)
					return
				}
				direct.Store(true)
				w.WriteHeader(204)
				return
			}
			mode := "rule"
			if direct.Load() {
				mode = "direct"
			}
			fmt.Fprintf(w, "{\"mode\":%q}", mode)
		case "/proxies/US B/delay":
			started <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(8 * time.Second):
			}
		case "/proxies/US A/delay":
			fmt.Fprint(w, "{\"delay\":42}")
		case "/connections":
			fmt.Fprintf(w, "{\"downloadTotal\":%d,\"uploadTotal\":1,\"connections\":[]}", requests.Add(1)*1024)
		case "/proxies":
			fmt.Fprint(w, "{\"proxies\":{\"Group\":{\"type\":\"Selector\",\"all\":[\"First\",\"US A\",\"US B\"],\"now\":\"First\"},\"US A\":{\"type\":\"HTTP\"},\"US B\":{\"type\":\"HTTP\"},\"First\":{\"type\":\"HTTP\"}}}")
		default:
			w.WriteHeader(404)
		}
	}))
	defer endpoint.Close()
	if e := saveJSON(filepath.Join(a.data, "config.json"), object{"secret": "fixture", "external-controller": strings.TrimPrefix(endpoint.URL, "http://"), "mode": "rule"}); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli.path, "--lang", "en", "ui")
	cmd.Dir = cli.home
	cmd.Env = []string{"HOME=" + cli.home, "TERM=xterm", "PATH=/nonexistent", "DOMINO_NO_UPDATE_CHECK=1"}
	send, expect, master := startTerminal(t, cmd)
	expect(workspacePrompt)
	send("/mode direct\r")
	expect("Current mode")
	expect("Direct mode")
	expect(workspacePrompt)
	if !direct.Load() {
		t.Fatal("local mode change not applied")
	}
	send("/nodes\r")
	expect("Group")
	send("\r")
	expect("US A")
	send("\x1b")
	expect(workspacePrompt)
	send("/select US\r")
	expect("Choose node")
	expect("US B")
	send("\x1b")
	expect(workspacePrompt)
	send("/test\r")
	expect("All profiles")
	send("\x1b")
	expect(workspacePrompt)
	send("/rules\r")
	expect("Show runtime rules")
	send("\x1b")
	expect(workspacePrompt)
	send("/uninstall\r")
	expect("Preview cleanup")
	send("\x1b")
	expect(workspacePrompt)
	send("/test --node 'US B'\r")
	expect("Running test")
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("test did not start")
	}
	send("/traffic --inline\r")
	expect("Sampling")
	send("\x03")
	expect("Interrupted")
	send("/hel")
	expect("Monitoring live")
	send("p\r")
	expect("Type to filter, ↑↓")
	expect(workspacePrompt)
	send("\x1b")
	expect("\033[2K")
	expect(workspacePrompt)
	send("/nodes\r")
	expect("Group")
	send("\r")
	expect("US A")
	send("US")
	expect("❯ \x1b[0mUS")
	send("\x14")
	expect("US A  ·  42 ms")
	expect("\x1b[28;7H")
	for _, size := range []unix.Winsize{{Row: 48, Col: 135}, {Row: 24, Col: 80}} {
		if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &size); err != nil {
			t.Fatal(err)
		}
		expect("US A")
		expect(strings.Repeat("─", int(size.Col)))
		expect("❯ \x1b[0mUS")
		expect(fmt.Sprintf("\x1b[%d;7H", size.Row-2))
	}
	send("\x04")
	io.Copy(io.Discard, master)
	if e := cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	if requests.Load() < 2 {
		t.Fatal("traffic not refreshed")
	}
}

func TestWorkspaceCompletion(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if e := os.Symlink(base, home); e != nil {
		t.Fatal(e)
	}
	a := newApp(home)
	node := "[HY2]美国 BGP002 O'Reilly $(touch SHOULD_NOT_EXIST)"
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(saveJSON(filepath.Join(a.prefs, "subscriptions/index.json"), object{"items": []object{{"name": "xlink"}, {"name": "机场 配置"}, {"name": "evil\nname"}}}))
	check(save(filepath.Join(a.data, "cache.yaml"), []byte("proxies: [{name: cached-node}]\n")))
	check(save(filepath.Join(base, "escape.yaml"), []byte("proxies: [{name: cached-escape}]\n")))
	check(os.Symlink(filepath.Join(base, "escape.yaml"), filepath.Join(a.data, "link.yaml")))
	check(saveJSON(filepath.Join(a.data, "config.json"), object{"proxies": []object{{"name": node}}, "proxy-groups": []object{{"name": "节点选择"}}, "proxy-providers": object{"a": object{"path": "cache.yaml", "url": "https://example.invalid/never-fetch"}, "b": object{"path": "link.yaml"}}}))
	for _, tc := range []struct {
		args     string
		expected string
	}{
		{"switch|", "xlink|机场 配置"}, {"select|cached", "cached-node"}, {"select|--group|", "节点选择"}, {"host|select|", ""}, {"select|[", node}, {"shell|", "off|on|status"}, {"completion|", "bash|zsh"}, {"catch|a", "all"}, {"mode|--set|g", "global"},
	} {
		mode, items := a.complete(strings.Split(tc.args, "|"))
		if mode != "values" || strings.Join(items, "|") != tc.expected {
			t.Errorf("%q -> %q, %q", tc.args, mode, items)
		}
	}
	for input, want := range map[string][]string{
		"/select [":              {"select", node},
		"/switch \"机场 ":          {"switch", "机场 配置"},
		"/select --group '节":     {"select", "--group", "节点选择"},
		"/mode di":               {"mode", "--set", "direct"},
		"/traf":                  {"traffic"},
		"/test --timeout 1000 机": {"test", "--timeout", "1000", "机场 配置"},
	} {
		line, pos, ok := a.completeWorkspace(input, len(input), '\t')
		got, e := workspaceArgs(line)
		if !ok || e != nil || pos != len(line) || !reflect.DeepEqual(got, want) {
			t.Errorf("%q => %q => %q, %v", input, line, got, e)
		}
	}
	for _, name := range []string{"HK|01", "Tokyo(2)", "节点&新", "O'Reilly", "a\\b", "\"一\"", "a;b", "$HOME", "配置 $(example)"} {
		line := "/select '" + strings.ReplaceAll(name, "'", "'\\''") + "'"
		if words, e := workspaceArgs(line); e != nil || len(words) != 2 || words[1] != name {
			t.Errorf("%s => %q", line, words)
		}
	}
	if words, e := workspaceArgs("/add example --url https://example.invalid/x?a=1&b=2"); e != nil || len(words) != 4 || words[3] != "https://example.invalid/x?a=1&b=2" {
		t.Fatal("truncated query")
	}
}

func TestWorkspaceFrame(t *testing.T) {
	mem := uint64(5 << 20)
	sample := counters{Memory: &mem, UploadTotal: 20, DownloadTotal: 99}
	history := [][2]float64{{0, 0}, {1, 2}, {10, 1024}}
	v := workspaceView{app: newApp(t.TempDir()), sample: sample, speed: history, last: time.Now()}
	v.app.zh = false
	for w := 0; w <= 100; w++ {
		var frame strings.Builder
		for _, line := range v.monitor(w) {
			frame.WriteString(line.text)
		}
		if w == 100 {
			for _, value := range []string{"5.0 MiB", "1.0 KiB/s", "10.0 B/s", "99 B", "▁█", "Esc or /traffic"} {
				if !strings.Contains(frame.String(), value) {
					t.Errorf("missing %q in %s", value, frame.String())
				}
			}
		}
	}
}

func TestWorkspaceLayout(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	a := newApp(t.TempDir())
	info := workspaceInfo{location: "localhost", mode: "rule", name: strings.Repeat("配置A", 100), state: "Online", port: 17897, online: true, groups: 3, nodes: 7}
	for _, size := range [][2]int{{100, 30}, {60, 30}, {80, 10}, {40, 36}, {21, 9}} {
		lines := a.workspaceHeader(info, size[0], size[1])
		want := 2
		if size[0] >= 76 && size[1] >= 22 {
			want = 5
		} else if size[0] >= 48 && size[1] >= 28 {
			want = 9
		}
		if len(lines) != want || !strings.Contains(strings.Join(lines, "\n"), "Online") {
			t.Fatal(lines)
		}
		for _, line := range lines {
			if textWidth(line) >= size[0] {
				t.Fatalf("line wrapped: %q", line)
			}
		}
	}
	if textWidth("你a好") != 5 || fitText("配置A", 4) != "配…" {
		t.Fatal("wide characters")
	}
}

func startTerminal(t *testing.T, cmd *exec.Cmd) (func(string), func(string), *os.File) {
	t.Helper()
	master, e := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { master.Close() })
	slave, e := os.OpenFile(testTerminalName(t, master), os.O_RDWR|unix.O_NOCTTY, 0)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { slave.Close() })
	if e = unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 30, Col: 100}); e != nil {
		t.Fatal(e)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	slave.Close()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	pending := ""
	expect := func(pattern string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(pending, pattern) {
			fds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
			n, err := unix.Poll(fds, 100)
			if err == unix.EINTR {
				continue
			}
			if err != nil || time.Now().After(deadline) {
				if len(pending) > 1300 {
					pending = pending[len(pending)-1300:]
				}
				t.Fatalf("expected %q, %v, got %q", pattern, err, pending)
			}
			if n == 0 {
				continue
			}
			var block [4096]byte
			n, err = master.Read(block[:])
			if err != nil {
				t.Fatal(err)
			}
			pending += string(block[:n])
			if strings.Contains(pending, "private-fixture") {
				t.Fatal("hidden input was echoed")
			}
		}
		pending = pending[strings.Index(pending, pattern)+len(pattern):]
	}
	send := func(input string) {
		t.Helper()
		if _, err := master.WriteString(input); err != nil {
			t.Fatal(err)
		}
	}

	return send, expect, master
}

func TestWorkspaceTerminalPresentation(t *testing.T) {
	cli := isolatedCLI(t)
	for _, tc := range []struct {
		lang        string
		plain, json bool
	}{{"en", false, false}, {"zh", false, false}, {"en", true, false}, {"en", false, true}} {
		args := []string{"--lang", tc.lang}
		if tc.json {
			args = append(args, "list", "--json")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli.path, args...)
		cmd.Env = []string{"HOME=" + cli.home, "TERM=xterm-256color", "DOMINO_NO_UPDATE_CHECK=1", "PATH=/nonexistent"}
		if tc.plain {
			cmd.Env = append(cmd.Env, "NO_COLOR=1")
		}
		_, _, master := startTerminal(t, cmd)
		data, _ := io.ReadAll(master)
		master.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		s := string(data)
		if tc.json {
			if !json.Valid(data) || strings.Contains(s, "\x1b") || strings.HasPrefix(s, "\r\n") {
				t.Fatal("decorated machine output")
			}
			continue
		}
		if !strings.HasPrefix(s, "\r\n") || !strings.HasSuffix(s, "\r\n\r\n") || !strings.Contains(s, "▉") {
			t.Fatalf("missing spacing or logo, length %d", len(s))
		}
		if tc.plain && strings.Contains(s, "\x1b") || !tc.plain && (!strings.Contains(s, "38;2;105;201;181") || !strings.Contains(s, "1;36m")) {
			t.Fatalf("unexpected palette %+v", tc)
		}
	}
}

func TestShellStatusReload(t *testing.T) {
	c := isolatedCLI(t)
	// A clean Linux HOME may trigger zsh-newuser-install, which waits for
	// input before the test can source Domino. Simulate an existing user.
	if err := save(filepath.Join(c.home, ".zshrc"), []byte("# isolated terminal fixture\n")); err != nil {
		t.Fatal(err)
	}
	a := newApp(c.home)
	bin := filepath.Join(filepath.Dir(a.data), "cli/domino")
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(c.path, bin); err != nil {
		t.Fatal(err)
	}
	loader, err := assets.ReadFile("assets/proxy.env")
	if err != nil {
		t.Fatal(err)
	}
	if err = save(filepath.Join(a.prefs, "proxy.env"), loader); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{"/bin/zsh", "/bin/bash"} {
		if _, err := os.Stat(sh); err != nil {
			continue
		}
		t.Run(filepath.Base(sh), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, sh, "-ic", `
command domino shell status
echo prompt
. "$HOME/.config/domino/proxy.env"
domino shell status
echo prompt
DOMINO_SHELL_MODE=manual
domino --lang zh shell status
`)
			cmd.Env = []string{"HOME=" + c.home, "TERM=xterm", "PATH=" + filepath.Dir(bin), "NO_COLOR=1", "DOMINO_LANG=en", "DOMINO_NO_UPDATE_CHECK=1"}
			_, _, master := startTerminal(t, cmd)
			data, _ := io.ReadAll(master)
			master.Close()
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v: %q", err, data)
			}
			s := strings.ReplaceAll(string(data), "\r", "")
			if strings.Count(s, "source ~/.config/domino/proxy.env") != 1 || !strings.Contains(s, "  Current terminal  Using original proxy settings\n\n") || !strings.Contains(s, "  当前终端  手动模式\n\n") || strings.Contains(s, "\n\n\n") {
				t.Fatalf("shell status layout %q", s)
			}
		})
	}
	if out := string(c.invoke("auto\x00unavailable\x00", 0, "shell-summary")); !strings.Contains(out, "source ~/.config/domino/proxy.env") {
		t.Fatal(out)
	}
}

func TestWorkspaceCapturedStyles(t *testing.T) {
	v := workspaceView{}
	v.add("\x1b[1;36mDomino\x1b[0m  ·  \x1b[1mMode\x1b[0m\n\n  \x1b[2m当前模式\x1b[0m  \x1b[1mRule\x1b[0m\x1b[2J\n  \x1b[32m● Online\x1b[0m", "")
	want := "  Domino  ·  Mode\n  \n  当前模式  Rule\n  ● Online"
	if got := strings.Join(v.transcript(135, false), "\n"); got != want {
		t.Fatal(got)
	}
	for _, width := range []int{9, 20, 52, 80, 135} {
		for _, line := range v.transcript(width, true) {
			plain := terminalSequence.ReplaceAllString(line, "")
			if textWidth(plain) > width || strings.Contains(plain, "[") || strings.Contains(line, "\x1b[2J") {
				t.Fatalf("bad row %q", line)
			}
		}
	}
	painted := strings.Join(v.transcript(135, true), "\n")
	for _, tone := range []string{brand, muted, success} {
		if !strings.Contains(painted, "\x1b["+tone+"m") {
			t.Fatal(tone)
		}
	}
}
func TestWorkspaceLogoAndCounts(t *testing.T) {
	a := newApp(t.TempDir())
	a.zh = false
	for _, ui := range []bool{false, true} {
		lines := a.headerLines(workspaceInfo{online: true, counted: true, groups: 1, nodes: 1}, 135, 48, ui, true)
		s := strings.Join(lines, "\n")
		if !strings.Contains(s, "1 node / 1 group") || strings.Contains(s, "1 groups") || !strings.Contains(s, "▉\x1b[49;38;2;76;174;157m╗") {
			t.Fatal("logo background or grammar")
		}
	}
	for _, s := range []string{"List all profiles managed by Domino", "列出全部已托管的代理配置"} {
		for _, line := range wrapDescription(s, 10) {
			if textWidth(line) > 10 {
				t.Fatal(line)
			}
		}
	}
}

func TestParityProfileManager(t *testing.T) {
	cli := isolatedCLI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli.path, "--lang", "en", "ui")
	cmd.Env = []string{"HOME=" + cli.home, "TERM=xterm-256color", "NO_COLOR=1", "PATH=/nonexistent", "DOMINO_NO_UPDATE_CHECK=1"}
	send, expect, master := startTerminal(t, cmd)
	expect(workspacePrompt)
	send("/list\r")
	expect("[ Add ]")
	send("\t\r")
	expect("Profile name")
	send("all\r")
	expect("HTTPS subscription URL")
	send("invalid\r")
	expect("Invalid HTTPS")
	send("\t\r")
	expect("Profile name")
	send("all\r")
	expect("HTTPS subscription URL")
	send("https://example.invalid/private-fixture\r")
	expect("✓ add")
	send("\x1b")
	expect(workspacePrompt)
	send("/update\r")
	expect("Update all subscriptions")
	send("\x1b")
	expect(workspacePrompt)
	send("\x04")
	io.Copy(io.Discard, master)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	rows := sequence(cli.json("", 0, "list", "--json")["configs"])
	if len(rows) != 1 || mapping(rows[0])["name"] != "all" {
		t.Fatal("missing profile")
	}
	if !reflect.DeepEqual(profileUpdate("all"), []string{"configs", "--update", "all"}) {
		t.Fatal("single profile would trigger bulk update")
	}
}

func TestParityAgentAndScan(t *testing.T) {
	c := isolatedCLI(t)
	for _, tc := range []struct {
		cmd, code string
		status    int
	}{
		{"uninstall", "UNSUPPORTED_OPERATION", 3}, {"doctor", "UNSUPPORTED_OPERATION", 3}, {"list --import-current demo", "UNSUPPORTED_OPERATION", 3}, {"rollback", "OPERATION_FAILED", 8}, {"rename old new", "SUBSCRIPTION_NOT_FOUND", 3}, {"select --node n", "INVALID_ARGUMENT", 2},
	} {
		doc := c.json("", tc.status, append([]string{"--output=json", "--dry-run"}, strings.Fields(tc.cmd)...)...)
		if mapping(doc["error"])["code"] != tc.code || doc["changed"] != false {
			t.Fatal(tc.cmd, doc["error"])
		}
	}
	a := newApp(c.home)
	if _, w := a.discover(); len(w) != 0 {
		t.Fatal("missing client must not trigger an invalid index warning")
	}
}
