// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type delayTransport func(*http.Request) (*http.Response, error)

func (f delayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func delayResponse(data string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}
}

func TestDelayConcurrency(t *testing.T) {
	a := newApp(t.TempDir())
	var s subscriptions
	for i := 0; i < 8; i++ {
		item := record{}
		item.put("name", fmt.Sprintf("config-%d", i))
		item.put("id", fmt.Sprintf("%032x", i))
		if i != 6 {
			item.put("revision", strings.Repeat("b", 32))
		}
		s.items = append(s.items, item)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run := newDelayRun(ctx)
	live := object{}
	for i := 0; i < 16; i++ {
		live[fmt.Sprintf("n%d", i)] = object{"type": "http"}
	}
	inventory, _ := json.Marshal(object{"proxies": live})
	var cores, nodes, peakCores, peakNodes int
	var mu sync.Mutex
	full := make(chan struct{})
	allCores := make(chan struct{})
	transport := delayTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/proxies" {
			return delayResponse(string(inventory)), nil
		}
		mu.Lock()
		nodes++
		if nodes > peakNodes {
			peakNodes = nodes
			if nodes == 32 {
				close(full)
			}
		}
		mu.Unlock()
		defer func() { mu.Lock(); nodes--; mu.Unlock() }()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-full:
		}
		if strings.HasPrefix(req.URL.Path, "/proxies/n0/") {
			return nil, errors.New("timeout")
		}
		return delayResponse("{\"delay\":19}"), nil
	})
	rows, e := a.delaySummary(run, &s, func(item record) ([]object, error) {
		mu.Lock()
		cores++
		if cores > peakCores {
			peakCores = cores
			if cores == 3 {
				close(allCores)
			}
		}
		mu.Unlock()
		defer func() { mu.Lock(); cores--; mu.Unlock() }()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-allCores:
		}
		if item.text("name") == "config-7" {
			return nil, errors.New("PRIVATE failure")
		}
		c := &controller{Address: "fixture.invalid", client: &http.Client{Transport: transport}}
		return run.measure(c, options{"url": "https://example.invalid"})
	})
	if e != nil {
		t.Fatal(e)
	}
	if peakNodes != 32 || peakCores != 3 || cores != 0 || nodes != 0 {
		t.Fatalf("peak %d/%d remaining %d/%d", peakCores, peakNodes, cores, nodes)
	}
	if len(rows) != 8 || rows[6]["status"] != "uncached" || rows[7]["status"] != "error" {
		t.Fatal("lost failure rows")
	}
	for i, row := range rows {
		if row["name"] != s.items[i].text("name") {
			t.Fatal("reordered")
		}
		if i < 6 && (row["available"] != 15 || row["unavailable"] != 1) {
			t.Fatal(row)
		}
	}
	b, _ := json.Marshal(rows)
	if bytes.Contains(b, []byte("PRIVATE")) {
		t.Fatal("fixture error leaked")
	}
}

func TestDelayCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var inFlight atomic.Int32
	var started atomic.Int32
	run := newDelayRun(ctx)
	nodes := object{}
	for i := 0; i < 128; i++ {
		nodes[fmt.Sprint(i)] = object{"type": "http"}
	}
	inventory, _ := json.Marshal(object{"proxies": nodes})
	c := &controller{Address: "fixture.invalid", client: &http.Client{Transport: delayTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/proxies" {
			return delayResponse(string(inventory)), nil
		}
		inFlight.Add(1)
		defer inFlight.Add(-1)
		if started.Add(1) == 32 {
			cancel()
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}}
	_, e := run.measure(c, options{})
	if !errors.Is(e, context.Canceled) || started.Load() != 32 || inFlight.Load() != 0 || len(run.limit) != 0 {
		t.Fatalf("cancel: %v started %d active %d", e, started.Load(), inFlight.Load())
	}
}

func TestDelayIsolation(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	for _, name := range []string{"cache.db", "cache.db-wal", "source/config.json", "providers/test.yaml"} {
		if e := save(filepath.Join(root, name), []byte("proxies: []")); e != nil {
			t.Fatal(e)
		}
	}
	raw := object{"tun": object{"enable": true}, "mixed-port": 7890, "listeners": []string{"test"}, "external-controller-unix": "test", "rule-providers": object{"sample": object{}}, "rules": []string{"MATCH,REJECT"}, "proxy-providers": object{"pool": object{"type": "http", "path": "providers/test.yaml", "url": "https://private.invalid", "header": object{"key": "PRIVATE"}, "health-check": object{"enable": true}}}}
	if e := saveJSON(filepath.Join(root, "config.json"), raw); e != nil {
		t.Fatal(e)
	}
	if e := prepareDelayCore(context.Background(), root, work, "127.0.0.1:12345"); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(work, "config.json"))
	if e != nil {
		t.Fatal(e)
	}
	var doc object
	if e = json.Unmarshal(b, &doc); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"cache.db", "cache.db-wal", "source"} {
		if _, e = os.Stat(filepath.Join(work, name)); !os.IsNotExist(e) {
			t.Fatal(name)
		}
	}
	for _, k := range []string{"mixed-port", "listeners", "external-controller-unix", "tun", "rule-providers"} {
		if _, ok := doc[k]; ok {
			t.Fatal(k)
		}
	}
	provider := mapping(mapping(doc["proxy-providers"])["pool"])
	if provider["type"] != "file" || provider["url"] != nil || provider["header"] != nil || mapping(provider["health-check"])["enable"] != false {
		t.Fatal("provider could refresh")
	}
	if bytes.Contains(b, []byte("PRIVATE")) || !bytes.Contains(b, []byte("MATCH,DIRECT")) {
		t.Fatal("unsafe isolation")
	}
}

func TestDelaySelection(t *testing.T) {
	n, g := "node", "group"
	inventory := map[string]proxy{"group": {Type: "Selector", Now: &n, All: []string{n}}, "GLOBAL": {Type: "Selector", All: []string{g}, Now: &g}, "node": {Type: "http"}, "node2": {Type: "http"}, "direct-alias": {Type: "Direct"}}
	if !selectedDelayNodes("global", inventory)[n] || !selectedDelayNodes("rule", inventory)[n] || len(selectedDelayNodes("direct", inventory)) != 0 {
		t.Fatal("incorrect live selection")
	}
	if nodes, e := delayTargets(inventory, options{}); e != nil || len(nodes) != 2 {
		t.Fatal(nodes, e)
	}
	if nodes, e := delayTargets(inventory, options{"group": "rou"}); e != nil || len(nodes) != 1 || nodes[0] != n {
		t.Fatal(nodes, e)
	}
	inventory[g] = proxy{Type: "Selector", Now: &g, All: []string{g}}
	if len(selectedDelayNodes("rule", inventory)) != 0 {
		t.Fatal("cycle marked active")
	}
}

func TestDelayCommands(t *testing.T) {
	c := isolatedCLI(t)
	for _, args := range [][]string{{"test", "--help-all"}, {"demo@fixture", "test", "--help-all"}, {"delay", "--help-all"}} {
		if !bytes.Contains(c.invoke("", 0, args...), []byte("--group")) {
			t.Fatal("no detailed usage")
		}
	}
	c.invoke("", 0, "add", "all", "--url", "https://example.invalid/sub")
	for _, args := range [][]string{{"test", "--all", "--json"}, {"delay", "all", "--json"}, {"test", "--json"}} {
		b := c.invoke("", 0, args...)
		if !bytes.Contains(b, []byte("uncached")) || bytes.Contains(b, []byte("\x1b")) {
			t.Fatal(string(b))
		}
	}
	c.invoke("", 1, "test", "--config", "all")
	c.invoke("", 1, "test", "--all", "--node", "example")
}

func TestDisposableDelayProvider(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("requires disposable Mihomo")
	}
	a := newApp(t.TempDir())
	root, scratch := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", scratch)
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(os.MkdirAll(filepath.Dir(a.data), 0700))
	check(os.Symlink(core, filepath.Join(filepath.Dir(a.data), "mihomo")))
	check(save(filepath.Join(root, "providers/pool.yaml"), []byte("proxies: [{name: test-node, type: http, server: 192.0.2.1, port: 1080}]\n")))
	check(saveJSON(filepath.Join(root, "config.json"), object{"proxy-providers": object{"pool": object{"type": "http", "path": "providers/pool.yaml", "url": "https://example.invalid/unused"}}}))
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, stop, e := a.isolated(ctx, root)
		check(e)
		defer stop()
		var result struct{ Proxies map[string]proxy }
		check(c.request("GET", "/proxies", nil, &result))
		check(c.expandProviders(result.Proxies))
		nodes, e := delayTargets(result.Proxies, options{})
		check(e)
		if len(nodes) != 1 || nodes[0] != "test-node" {
			t.Fatal(nodes)
		}
	}()
	remaining, e := os.ReadDir(scratch)
	check(e)
	if len(remaining) > 0 {
		t.Fatal(remaining)
	}
}

func TestDelayReadiness(t *testing.T) {
	group := "DominoDelay-" + digest([]byte("fixture"))[:16]
	available := `{"providers":{"pool":{"proxies":[{"name":"cached"}]}}}`
	for _, tc := range []struct {
		members, providers string
		ready              bool
	}{
		{`["DIRECT"]`, `{"providers":{}}`, false},
		{`["DIRECT"]`, `{"providers":{"pool":{"proxies":[]}}}`, false},
		{`["DIRECT"]`, available, false},
		{`["DIRECT","cached"]`, available, true},
	} {
		c := &controller{Secret: "fixture", Address: "fixture.invalid", client: &http.Client{Transport: delayTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/proxies" {
				return delayResponse(fmt.Sprintf(`{"proxies":{"%s":{"all":%s}}}`, group, tc.members)), nil
			}
			if req.URL.Path != "/providers/proxies" {
				t.Fatal(req.URL.Path)
			}
			return delayResponse(tc.providers), nil
		})}}
		if c.delayReady(map[string]any{"pool": nil}) != tc.ready {
			t.Fatalf("unexpected readiness for %+v", tc)
		}
	}
}
