// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLegacyConfigFlags(t *testing.T) {
	cli := isolatedCLI(t)
	cli.invoke("", 0, "configs", "--add", "all", "--url=https://example.invalid/test", "--batch")
	cli.invoke("", 0, "configs", "--set-url=all", "--url", "https://example.invalid/next")
	cli.invoke("", 0, "configs", "--rename", "all", "--new-name", "常用")
	doc := cli.json("", 0, "configs", "--json")
	if list := sequence(doc["configs"]); len(list) != 1 || mapping(list[0])["name"] != "常用" {
		t.Fatal("rename not persisted")
	}
	cli.invoke("", 1, "configs", "--use=常用", "--remove=常用")
	cli.invoke("", 1, "configs", "--rename", "常用")
	cli.invoke("", 0, "configs", "--remove=常用")
	cli.invoke("", 0, "configs", "--update-all", "--json")
}
func TestUsageParser(t *testing.T) {
	for i, header := range []string{"total=5;upload=-1;download=2", "total=6;upload=1;upload=1;download=2", "upload=2;download=1", "upload=18446744073709551616;download=10;total=100", strings.Repeat(" ", 8193) + "upload=1;download=1;total=1"} {
		if parseUsage(header) != nil {
			t.Errorf("accepted invalid header %d", i)
		}
	}
	for n, want := range map[int]string{69: "normal", 70: "warning", 89: "warning", 90: "critical", 100: "critical", 101: "exceeded"} {
		h := fmt.Sprintf("Upload = 0; DOWNLOAD=%d; total=100; secret=42; expire=invalid", n)
		counters := parseUsage(h)
		if len(counters) != 3 {
			t.Fatal("unexpected accounting keys")
		}
		var p profile
		b, _ := json.Marshal(object{"usage": counters})
		if e := json.Unmarshal(b, &p); e != nil {
			t.Fatal(e)
		}
		if got := p.summary()["status"]; got != want {
			t.Errorf("at %d: got %v", n, got)
		}
	}
}
func TestUsageRefreshIsOfflineForDuplicates(t *testing.T) {
	a := newApp(t.TempDir())
	for _, name := range []string{"one", "two"} {
		if e := a.run([]string{"add", name, "--url", "https://example.invalid/sub"}); e != nil {
			t.Fatal(e)
		}
	}
	s, e := a.subscriptions()
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	if e = s.refreshUsage(func(string) (string, error) { calls++; return "upload=7;download=9;total=20", nil }); e != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, e)
	}
	if e = s.refreshUsage(func(string) (string, error) { return "", errors.New("temporary failure") }); e != nil {
		t.Fatal(e)
	}
	for _, v := range s.items {
		if v.text("usage_error") != "request_failed" || !strings.Contains(string(v["usage"]), "download") || v.text("revision") != "" {
			t.Fatal("stale quota or cache was lost")
		}
	}
	if e = s.refreshUsage(func(string) (string, error) { return "", nil }); e != nil {
		t.Fatal(e)
	}
	for _, v := range s.items {
		if string(v["usage"]) != "null" {
			t.Fatal("missing usage shown as zero")
		}
	}
}
func TestResourceRootsAndGeo(t *testing.T) {
	a := newApp(t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, "profiles")
	extra := t.TempDir()
	dest := t.TempDir()
	for path, data := range map[string]string{filepath.Join(root, "profiles.yaml"): "items: []", filepath.Join(root, "Country.mmdb"): "shared", filepath.Join(extra, "Country.mmdb"): "extra", filepath.Join(dir, "test.yaml"): "rules: []", filepath.Join(extra, "geosite.dat"): "site", filepath.Join(extra, "ASN.mmdb"): "asn"} {
		if e := save(path, []byte(data)); e != nil {
			t.Fatal(e)
		}
	}
	profile := object{"rules": []any{"AND,((GEOIP,CN),(SRC-IP-ASN,123)),DIRECT"}, "sub-rules": map[string]any{"sub": []any{"GEOSITE,category,DIRECT"}}}
	opts := options{"resource-dir": extra}
	if e := a.copyGeo(profile, dest, dir, false, opts); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "Country.mmdb")); string(b) != "shared" {
		t.Fatal("wrong Geo directory priority")
	}
	profile["geodata-mode"] = true
	// A private mirror missing geoip.dat must not leak to public sources.
	unavailable := httptest.NewTLSServer(http.NotFoundHandler())
	defer unavailable.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = unavailable.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	t.Setenv("DOMINO_RESOURCE_BASE", unavailable.URL)
	if a.copyGeo(profile, dest, dir, false, opts) == nil {
		t.Fatal("missing geoip.dat accepted")
	}
	if e := os.Symlink(filepath.Join(root, "Country.mmdb"), filepath.Join(dir, "Country.mmdb")); e != nil {
		t.Fatal(e)
	}
	if _, e := resourcePath([]string{dir, root}, "Country.mmdb"); !errors.Is(e, unsafeResource) {
		t.Fatal("symlink silently resolved")
	}
}
func TestSourceIntegrityAndAssociation(t *testing.T) {
	a := newApp(t.TempDir())
	s, e := a.subscriptions()
	if e != nil {
		t.Fatal(e)
	}
	item := record{}
	item.put("revision", strings.Repeat("a", 32))
	item.put("kind", "snapshot")
	root := s.cache(item)
	dir := t.TempDir()
	index := filepath.Join(dir, "profiles.yaml")
	path := filepath.Join(dir, "profiles", "saved.yaml")
	raw := []byte("proxies: [{name: A, type: http, server: 192.0.2.1, port: 8888}]")
	row := "{uid: selected, name: name, type: remote, file: saved.yaml, url: 'https://example.invalid/sub'}"
	writeIndex := func(entries string) {
		t.Helper()
		if e := save(index, []byte("current: another\nitems: ["+entries+"]")); e != nil {
			t.Fatal(e)
		}
	}
	writeIndex(row)
	profile, e := document(raw)
	if e != nil {
		t.Fatal(e)
	}
	if e = save(path, raw); e != nil {
		t.Fatal(e)
	}
	if e = writeSource(root, profile, raw, path, "file"); e != nil {
		t.Fatal(e)
	}
	if !validURL(s.subscriptionURL(item)) || item.text("url") != "" {
		t.Fatal("profile association lost or copied into snapshot")
	}
	for _, invalid := range []string{row + "," + row, strings.Replace(row, "https:", "http:", 1), strings.Replace(row, "saved.yaml", "other.yaml", 1), strings.Replace(row, "selected", "other", 1), strings.Replace(row, "remote", "local", 1)} {
		writeIndex(invalid)
		if s.subscriptionURL(item) != "" {
			t.Fatal("unsafe profile association")
		}
	}
	writeIndex(row)
	source := filepath.Join(root, "source")
	if e = save(filepath.Join(source, "config.json"), []byte("{}")); e != nil {
		t.Fatal(e)
	}
	if _, e = verifySource(source); e == nil || s.subscriptionURL(item) != "" {
		t.Fatal("tampered source accepted")
	}
	if _, e = verifySource(filepath.Join(root, "missing")); e != nil {
		t.Fatal("legacy cache rejected")
	}
}
func TestInactiveUpdateAndNamedAll(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("requires disposable Mihomo")
	}
	a := newApp(t.TempDir())
	if e := os.MkdirAll(a.data, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(core, filepath.Join(filepath.Dir(a.data), "mihomo")); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	var invalid atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Subscription-Userinfo", "upload=2;download=8;total=20")
		fmt.Fprintln(w, "mode: direct")
		fmt.Fprintln(w, "proxies: [{name: demo, type: http, server: 192.0.2.2, port: 8080}]")
		if invalid.Load() {
			fmt.Fprintln(w, "rules: ['MATCH,missing-group']")
		} else {
			fmt.Fprintln(w, "rules: ['MATCH,DIRECT']")
		}
	}))
	defer server.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	for _, name := range []string{"one", "all"} {
		if e := a.run([]string{"add", name, "--url", server.URL}); e != nil {
			t.Fatal(e)
		}
	}
	if e := a.run([]string{"configs", "--update=all"}); e != nil {
		t.Fatal(e)
	}
	s, e := a.subscriptions()
	if e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 || s.find("one").text("revision") != "" || s.find("all").text("revision") == "" || s.active != "" {
		t.Fatal("wrong profile updated")
	}
	var original, derived object
	root := s.cache(s.find("all"))
	if read(filepath.Join(root, "source/config.json"), &original) != nil || read(filepath.Join(root, "config.json"), &derived) != nil || original["mode"] != "direct" || derived["mode"] != "rule" {
		t.Fatal("upstream or runtime mode changed")
	}
	before, e := fileHash(s.index)
	if e != nil {
		t.Fatal(e)
	}
	invalid.Store(true)
	if a.run([]string{"configs", "--update", "all"}) == nil {
		t.Fatal("invalid candidate accepted")
	}
	after, e := fileHash(s.index)
	if e != nil || before != after {
		t.Fatal("invalid update changed registry")
	}
	entries, e := os.ReadDir(filepath.Join(filepath.Dir(s.index), "cache"))
	if e != nil || len(entries) != 1 {
		t.Fatal("failed revision leaked")
	}
}

func TestResourceMirror(t *testing.T) {
	a := newApp(t.TempDir())
	for _, bad := range []string{"http://example.invalid", "https://user@host", "https://host/dir/%2e%2e", "https://host/#", "https://host/?token"} {
		t.Setenv("DOMINO_RESOURCE_BASE", bad)
		if _, e := a.resourceBase(); e == nil {
			t.Error("invalid mirror allowed")
		}
	}
	var corrupt atomic.Bool
	var downloads atomic.Int32
	data := []byte("fixture-data")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mirror/geo/index.json":
			json.NewEncoder(w).Encode(object{"schema_version": 1, "files": object{"Country.mmdb": object{"sha256": digest(data)}}})
		case "/mirror/geo/Country.mmdb":
			downloads.Add(1)
			if corrupt.Load() {
				w.Write([]byte("wrong"))
			} else {
				w.Write(data)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	base := server.URL + "/mirror/"
	t.Setenv("DOMINO_RESOURCE_BASE", base)
	for _, url := range []string{base + "other/file", base + "mihomo/../file", base + "mihomo/file?x", base + "mihomo/%2E%2E/file"} {
		if allowedCoreURL(url, base, "", "") {
			t.Fatal("accepted invalid asset URL")
		}
	}
	source := object{"rules": []any{"GEOIP,CN,DIRECT"}}
	first := t.TempDir()
	if e := a.copyGeo(source, first, t.TempDir(), true); e != nil {
		t.Fatal(e)
	}
	corrupt.Store(true)
	if e := a.copyGeo(source, t.TempDir(), first, false); e != nil || downloads.Load() != 1 {
		t.Fatal("did not reuse verified file")
	}
	second := t.TempDir()
	if e := a.copyGeo(source, second, t.TempDir(), true); e == nil {
		t.Fatal("accepted wrong digest")
	}
	if _, e := os.Stat(filepath.Join(second, "Country.mmdb")); !os.IsNotExist(e) {
		t.Fatal("kept invalid file")
	}
}

func TestUpgradeGuardrails(t *testing.T) {
	a := newApp(t.TempDir())
	if enabled, e := a.autoUpgrade(); e != nil || enabled {
		t.Fatal("unexpected default")
	}
	for _, cfg := range []object{{"auto": true}, {"version": 2, "auto": true}, {"version": 1, "auto": 1}, {"version": 1, "auto": true, "other": true}} {
		if e := saveJSON(filepath.Join(a.prefs, "upgrade.json"), cfg); e != nil {
			t.Fatal(e)
		}
		if enabled, e := a.autoUpgrade(); e == nil || enabled {
			t.Fatal("invalid policy enabled installation")
		}
	}
	if e := a.withUpgradeLock(func() error {
		if a.withUpgradeLock(func() error { return nil }) == nil {
			t.Fatal("upgrade not serialized")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"/usr/bin/domino", "/opt/homebrew/Cellar/domino/2.0.0/bin/domino", "/tmp/Cellar/domino/bin/domino"} {
		var commands []string
		current := "2.0.0"
		inspect := func(name string, args ...string) (string, bool) {
			if name == "dpkg-query" {
				return "domino-proxy: /usr/bin/domino", true
			}
			return current, true
		}
		run := func(priv bool, name string, args ...string) error {
			commands = append(commands, name+" "+strings.Join(args, " "))
			if name == "brew" || args[0] == "install" {
				current = "2.1.0"
			}
			return nil
		}
		err := upgradePackage(path, "v2.1.0", true, inspect, run)
		if strings.HasPrefix(path, "/tmp") {
			if err == nil || len(commands) != 0 {
				t.Fatal("unverified install modified")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		want := "brew upgrade KJaebye/tap/domino"
		if path == "/usr/bin/domino" {
			want = "apt-get update;apt-get install --yes --only-upgrade domino-proxy=2.1.0-1"
		}
		if strings.Join(commands, ";") != want {
			t.Fatal(commands)
		}
		commands = nil
		if upgradePackage(path, "v2.1.0", true, inspect, run) != nil || len(commands) > 0 {
			t.Fatal("repeated package upgrade")
		}
	}
}

func TestXDGDiscovery(t *testing.T) {
	a := newApp(t.TempDir())
	config, data := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_DATA_HOME", data)
	wanted := map[string]int{
		filepath.Join(config, "clash/extra.yml"): 0, filepath.Join(config, "mihomo/config.yaml"): 0,
		filepath.Join(data, "io.github.clash-verge-rev.clash-verge-rev/profiles/sample.yaml"): 0,
	}
	for path := range wanted {
		if e := saveJSON(path, object{}); e != nil {
			t.Fatal(e)
		}
	}
	if e := saveJSON(filepath.Join(data, "io.github.clash-verge-rev.clash-verge-rev/profiles.yaml"), object{"items": []object{{"uid": "sample", "file": "sample.yaml", "name": "sample", "type": "local"}}}); e != nil {
		t.Fatal(e)
	}
	for _, path := range a.sources() {
		if _, ok := wanted[path]; ok {
			wanted[path]++
		}
	}
	for path, count := range wanted {
		if count != 1 {
			t.Errorf("found %d times: %s", count, path)
		}
	}
}

func TestScanSourceCompatibility(t *testing.T) {
	cli := isolatedCLI(t)
	root := filepath.Join(cli.home, ".config/clash-verge")
	file := filepath.Join(root, "profiles/saved.yaml")
	index := filepath.Join(root, "profiles.yaml")
	source := object{"mixed-port": 7897, "secret": "PRIVATE", "proxies": []object{{"name": "sample", "type": "http", "server": "fixture.invalid", "port": 80}}}
	if e := saveJSON(file, source); e != nil {
		t.Fatal(e)
	}
	if e := saveJSON(index, object{"current": "saved", "items": []object{{"uid": "saved", "name": "Example", "type": "remote", "file": "saved.yaml", "url": "https://fixture.invalid/PRIVATE"}}}); e != nil {
		t.Fatal(e)
	}
	plain := cli.json("", 3, "scan", "--source", file, "--json")
	if plain["client_current"] != true || plain["proxy"] != nil || plain["check_note"] == nil || plain["exit_checked"] != false {
		t.Fatal("saved profile was probed")
	}
	agent := cli.json("", 0, "--output", "json", "scan", "--source", file)
	if agent["operation"] != "source.inspect" || mapping(agent["data"])["profile_id"] != "saved" {
		t.Fatal("incorrect source.inspect")
	}
	if e := os.WriteFile(index, []byte("broken: [PRIVATE"), 0600); e != nil {
		t.Fatal(e)
	}
	result := cli.json("", 0, "scan", "--json")
	b, _ := json.Marshal(result)
	if len(sequence(result["sources"])) != 0 || len(sequence(result["warnings"])) != 1 || strings.Contains(string(b), "PRIVATE") {
		t.Fatal("invalid index exposed")
	}
	a := newApp(cli.home)
	delete(source, "mixed-port")
	id := strings.Repeat("a", 32)
	for path, doc := range map[string]object{
		filepath.Join(a.data, "config.json"):               source,
		filepath.Join(a.data, "subscription.json"):         {"id": id},
		filepath.Join(a.prefs, "subscriptions/index.json"): {"schema": 1, "items": []object{{"id": id, "kind": "snapshot", "name": "Fixture"}}},
	} {
		if e := saveJSON(path, doc); e != nil {
			t.Fatal(e)
		}
	}
	result = cli.json("", 0, "scan", "--json")
	rows := sequence(result["sources"])
	if len(rows) != 1 || mapping(rows[0])["current_config"] != "Fixture" || mapping(result["managed_configs"])["active"] != "Fixture" {
		t.Fatal("managed config missing")
	}
}
