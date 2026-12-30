// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type releaseFixture func(*http.Request) (*http.Response, error)

func (f releaseFixture) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func githubOnly(r releaseFixture) []releaseSource {
	return []releaseSource{{endpoint: releaseEndpoint, transport: r}}
}

func releaseReply(t *testing.T, body string) releaseFixture {
	t.Helper()
	return func(req *http.Request) (*http.Response, error) {
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) > 16*time.Second || req.Method != "GET" || req.URL.String() != releaseEndpoint || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("User-Agent") != "Domino/"+version || req.Header.Get("Accept") != "application/vnd.github+json" {
			t.Fatal("unexpected release request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}, nil
	}
}

const nextRelease = `{"tag_name":"v99.0.0","draft":false,"prerelease":false}`

func TestUpgradeRelease(t *testing.T) {
	for _, bad := range []string{"[]", "{}", `{"tag_name":"v99.0.0"}`, strings.Replace(nextRelease, "false", "true", 1), strings.Replace(nextRelease, "false}", "true}", 1), strings.Replace(nextRelease, "v99", "v099", 1), strings.Replace(nextRelease, "0.0", "0.0-rc1", 1), strings.Replace(nextRelease, "0.0", "0.0;PRIVATE", 1), nextRelease + strings.Repeat(" ", maxReleaseBytes)} {
		if tag, err := githubOnly(releaseReply(t, bad))[0].fetch(2 * time.Second); tag.Tag != "" || err != errReleaseUnavailable {
			t.Fatal("invalid release accepted")
		}
	}
	if !newer("v1.3.10", "1.3.2") || newer("v1.3.2", "1.3.10") || newer("v2.0.0", "2.0.0") || !newer("v2.0.0", "2.0.0-dev") {
		t.Fatal("incorrect version ordering")
	}
}
func TestUpgradeStartup(t *testing.T) {
	a := newApp(t.TempDir())
	a.zh = false
	var out bytes.Buffer
	var calls []bool
	apply := func(release stableRelease, automatic bool) error {
		tag := release.Tag
		if tag != "v99.0.0" {
			t.Fatal(tag)
		}
		calls = append(calls, automatic)
		return nil
	}
	check := func(r releaseFixture, install, startup bool) string {
		t.Helper()
		out.Reset()
		if err := a.reportUpgrade(&out, githubOnly(r), install, startup, apply); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	next := releaseReply(t, nextRelease)
	current := releaseReply(t, strings.Replace(nextRelease, "v99", "v1", 1))
	if s := check(current, false, true); s != "" {
		t.Fatal(s)
	}
	if s := check(current, true, false); !strings.Contains(s, "no upgrade needed") {
		t.Fatal(s)
	}
	if s := check(next, false, false); !strings.Contains(s, "Version 99.0.0 available") || !strings.Contains(s, "domino upgrade") || !strings.Contains(s, "https://github.com/KJaebye/domino/releases/tag/v99.0.0") {
		t.Fatal(s)
	}
	if _, err := os.Stat(filepath.Join(a.prefs, "upgrade.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected policy write")
	}
	offline := releaseFixture(func(*http.Request) (*http.Response, error) { return nil, errors.New("PRIVATE") })
	if err := os.Remove(filepath.Join(a.home, ".cache/domino/release.json")); err != nil {
		t.Fatal(err)
	}
	if s := check(offline, false, true); strings.Contains(s, "PRIVATE") || !strings.Contains(s, "unavailable") {
		t.Fatal(s)
	}
	if err := a.reportUpgrade(&out, githubOnly(offline), false, false, apply); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("explicit check must fail safely")
	}
	if err := a.upgrade([]string{"auto", "on"}); err != nil {
		t.Fatal(err)
	}
	check(next, false, false)
	if len(calls) != 0 {
		t.Fatal("unexpected installation")
	}
	check(next, false, true)
	check(next, true, false)
	if len(calls) != 2 || !calls[0] || calls[1] {
		t.Fatal(calls)
	}
	a.zh = true
	out.Reset()
	if err := a.reportUpgrade(&out, githubOnly(next), true, false, func(stableRelease, bool) error { return errors.New("failed") }); err == nil || strings.Contains(out.String(), "已核验") {
		t.Fatal("unverified upgrade reported as success")
	}
}

func TestUpgradeCLI(t *testing.T) {
	c := isolatedCLI(t)
	policy := filepath.Join(c.home, ".config/domino/upgrade.json")
	c.invoke("", 0, "upgrade", "auto", "status")
	if _, e := os.Stat(policy); !os.IsNotExist(e) {
		t.Fatal("status changed settings")
	}
	for _, opt := range []string{"on", "off"} {
		c.invoke("", 0, "upgrade", "auto", opt)
		info, e := os.Stat(policy)
		if e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("policy not private")
		}
		a := newApp(c.home)
		if enabled, e := a.autoUpgrade(); e != nil || enabled != (opt == "on") {
			t.Fatal(enabled, e)
		}
	}
	a := newApp(c.home)
	for args, want := range map[string]string{"upgrade ": "auto check geo mihomo", "upgrade geo ": "", "upgrade mihomo ": "", "upgrade auto ": "off on status"} {
		_, got := a.complete(strings.Split(args, " "))
		if strings.Join(got, " ") != want {
			t.Fatalf("%s: %v", args, got)
		}
	}
}

func TestUpgradeAPTAuthentication(t *testing.T) {
	inspect := func(name string, args ...string) (string, bool) {
		if name == "dpkg-query" {
			return "domino-proxy: /usr/bin/domino", true
		}
		return "2.0.0", true
	}
	for _, automatic := range []bool{true, false} {
		var commands []string
		run := func(privileged bool, name string, args ...string) error {
			if privileged != (name == "apt-get") {
				t.Fatal("unexpected privilege level")
			}
			commands = append(commands, name+" "+args[0])
			return nil
		}
		// A successful package-manager exit is insufficient when readback is unchanged.
		if upgradePackage("/usr/bin/domino", "v2.1.0", automatic, inspect, run) == nil {
			t.Fatal("missing readback failure")
		}
		want := "apt-get update,apt-get install"
		if !automatic && os.Geteuid() != 0 {
			want = "sudo -v," + want
		}
		if strings.Join(commands, ",") != want {
			t.Fatal(commands)
		}
	}
}

func TestUpgradeDispatch(t *testing.T) {
	// Exercise the same dispatch as the interactive CLI with no external requests.
	a := newApp(t.TempDir())
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	checks := 0

	http.DefaultTransport = releaseFixture(func(req *http.Request) (*http.Response, error) {
		checks++
		if req.URL.String() != catalogEndpoint {
			t.Fatal(req.URL)
		}
		return catalogResponse(), nil
	})
	invoke := func(expected int, args ...string) {
		t.Helper()
		if e := a.run(args); e != nil || checks != expected {
			t.Fatalf("args %v: %d checks, error %v", args, checks, e)
		}
	}
	t.Setenv("DOMINO_NO_UPDATE_CHECK", "0")
	invoke(1)
	invoke(1)
	invoke(1, "--version")
	invoke(1, "upgrade", "--help")
	invoke(1, "list", "--json")
	invoke(1, "upgrade", "auto", "status")
	t.Setenv("DOMINO_NO_UPDATE_CHECK", "1")
	invoke(1)
	invoke(2, "upgrade", "check")
	if _, err := os.Stat(filepath.Join(a.prefs, "upgrade.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected policy write")
	}
}

func TestStandaloneUpgradeNotice(t *testing.T) {
	a := newApp(t.TempDir())
	if packageLauncher(filepath.Join(a.home, ".local/share/domino/cli/domino")) != "" {
		t.Fatal("standalone treated as managed package")
	}
	for _, zh := range []bool{false, true} {
		a.zh = zh
		for _, mode := range [][2]bool{{false, false}, {true, false}, {false, true}} {
			var out strings.Builder
			err := a.reportUpgrade(&out, githubOnly(releaseReply(t, nextRelease)), mode[0], mode[1], nil)
			if (err != nil) != mode[0] {
				t.Fatal(err)
			}
			msg := out.String()
			if err != nil {
				msg = err.Error()
			}
			if strings.Contains(msg, "domino upgrade") || !strings.Contains(msg, "/releases/tag/v99.0.0") {
				t.Fatal(msg)
			}
		}
	}
}
