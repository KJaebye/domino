// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOptionTransaction(t *testing.T) {
	for _, reject := range []bool{false, true} {
		name := "persist"
		if reject {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			a := newApp(t.TempDir())
			var mu sync.Mutex
			mode := "rule"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("Authorization") != "Bearer local-test" || r.URL.Path != "/configs" {
					http.Error(w, "invalid request", 400)
					return
				}
				if r.Method == "PATCH" {
					var patch struct{ Mode string }
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						t.Error(err)
						return
					}
					mode = patch.Mode
					w.WriteHeader(204)
					return
				}
				reported := mode
				if reject && mode == "direct" {
					reported = "global"
				}
				json.NewEncoder(w).Encode(object{"mode": reported})
			}))
			defer server.Close()
			path := filepath.Join(a.data, "config.json")
			raw := []byte(`{"secret":"local-test","external-controller":"` + strings.TrimPrefix(server.URL, "http://") + `","mode":"rule","id":9007199254740993}`)
			if err := save(path, raw); err != nil {
				t.Fatal(err)
			}
			err := a.run([]string{"mode", "--set", "direct"})
			if (err != nil) != reject {
				t.Fatalf("unexpected result %v", err)
			}
			var saved map[string]json.RawMessage
			if err := read(path, &saved); err != nil {
				t.Fatal(err)
			}
			want := "direct"
			if reject {
				want = "rule"
			}
			mu.Lock()
			defer mu.Unlock()
			if mode != want || string(saved["mode"]) != "\""+want+"\"" || string(saved["id"]) != "9007199254740993" {
				t.Fatal("runtime or saved state mismatch")
			}
		})
	}
}

func TestRejectExternalController(t *testing.T) {
	a := newApp(t.TempDir())
	for _, addr := range []string{"localhost:9000", "127.0.0.1:80@other", "127.0.0.1:65536", "0.0.0.0:81"} {
		b, _ := json.Marshal(object{"external-controller": addr, "secret": "test"})
		if err := save(filepath.Join(a.data, "config.json"), b); err != nil {
			t.Fatal(err)
		}
		if _, err := a.connect(); err == nil {
			t.Fatalf("accepted %s", addr)
		}
	}
}

func TestNoPartialCommand(t *testing.T) {
	a := newApp(t.TempDir())
	for _, args := range [][]string{{"-bad-host", "list"}, {"mode", "--set", "direct", "--dry-run"}, {"select", "--group", "x"}, {"connections", "--all", "--close", "id"}, {"rules", "add", "test", "--unknown"}, {"list", "--output=json"}} {
		if err := a.run(args); err != errUsage {
			t.Fatalf("partially handled %q: %v", args, err)
		}
	}
}

func TestPreferences(t *testing.T) {
	a := newApp(t.TempDir())
	path := filepath.Join(a.prefs, "preferences.json")
	if err := save(path, []byte(`{"custom":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := a.run([]string{"lang", "zh"}); err != nil {
		t.Fatal(err)
	}
	var prefs object
	if err := read(path, &prefs); err != nil || prefs["custom"] != true || prefs["language"] != "zh" {
		t.Fatal("preferences mismatch")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe file permissions")
	}
}

func TestProfileLifecycle(t *testing.T) {
	a := newApp(t.TempDir())
	run := func(args ...string) {
		t.Helper()
		if err := a.run(args); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "one", "--url", "https://example.org/test")
	run("rename", "one", "two")
	run("set-url", "two", "--url", "https://example.org/new")
	path := filepath.Join(a.prefs, "subscriptions/index.json")
	var registry struct{ Items []profile }
	if err := read(path, &registry); err != nil || len(registry.Items) != 1 {
		t.Fatal("missing profile")
	}
	p := registry.Items[0]
	if p.Name != "two" || p.URL != "https://example.org/new" {
		t.Fatal("profile mismatch")
	}
	marker := filepath.Join(a.data, "subscription.json")
	if err := save(marker, []byte(`{"id":"`+p.ID+`"}`)); err != nil {
		t.Fatal(err)
	}
	if a.run([]string{"remove", "two"}) == nil {
		t.Fatal("removed active profile")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	run("remove", "two")
	if err := read(path, &registry); err != nil || len(registry.Items) != 0 {
		t.Fatal("removal failed")
	}
}

func TestProviderInventory(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/providers/proxies" {
			t.Errorf("unexpected route %q", r.URL.Path)
		}
		w.Write([]byte(`{"providers":{"A":{"proxies":[{"name":"demo","type":"Http"}]},"B":{"proxies":[{"name":"demo","type":"Socks5"}]}}}`))
	}))
	defer server.Close()
	c := controller{Address: strings.TrimPrefix(server.URL, "http://"), client: server.Client()}
	nodes := map[string]proxy{"pick": {All: []string{"demo"}}}
	if err := c.expandProviders(nodes); err != nil {
		t.Fatal(err)
	}
	if nodes["A::demo"].delayPath != "/providers/proxies/A/demo/healthcheck" || nodes["B::demo"].Type != "Socks5" {
		t.Fatal("lost provider identities")
	}
}
func TestResourceBoundaries(t *testing.T) {
	root := t.TempDir()
	cert := filepath.Join(root, "client.pem")
	if err := save(cert, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	profile := map[string]any{"certificate": cert}
	if packageCerts(profile, []string{root}, t.TempDir(), true) == nil {
		t.Fatal("subscription read local resource")
	}
	if packageCerts(profile, []string{t.TempDir()}, t.TempDir(), false) == nil {
		t.Fatal("accepted outside certificate")
	}
	if err := packageCerts(profile, []string{root}, t.TempDir(), false); err != nil || !strings.HasPrefix(str(profile["certificate"]), "certs/") {
		t.Fatal("certificate was not packaged")
	}
	if _, err := sourceSelections(object{}, "fixture", options{"controller": "http://example.invalid"}); err == nil {
		t.Fatal("remote source controller accepted")
	}
}
