// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGeoLocalFirst(t *testing.T) {
	a := newApp(t.TempDir())
	country := filepath.Join(a.data, "Country.mmdb")
	if e := save(country, []byte("local")); e != nil {
		t.Fatal(e)
	}
	var indexes, sites atomic.Int32
	var corrupt atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geo/index.json":
			indexes.Add(1)
			json.NewEncoder(w).Encode(object{"schema_version": 1, "files": object{"Country.mmdb": object{"sha256": digest([]byte("new"))}, "geosite.dat": object{"sha256": digest([]byte("site"))}}})
		case "/geo/geosite.dat":
			sites.Add(1)
			if corrupt.Load() {
				w.Write([]byte("corrupt"))
				return
			}
			w.Write([]byte("site"))
		case "/geo/Country.mmdb":
			if !corrupt.Load() {
				t.Error("unexpected country download")
			}
			w.Write([]byte("new"))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	t.Setenv("DOMINO_RESOURCE_BASE", server.URL)
	p := object{"rules": []any{"GEOIP,CN,DIRECT"}}
	if err := a.copyGeo(p, t.TempDir(), "", true); err != nil || indexes.Load() != 0 {
		t.Fatal("cache hit contacted mirror", err)
	}
	p["rules"] = []any{"GEOIP,CN,DIRECT", "GEOSITE,cn,DIRECT"}
	dest := t.TempDir()
	if err := a.copyGeo(p, dest, "", true); err != nil || indexes.Load() != 1 || sites.Load() != 1 {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dest, "Country.mmdb"))
	if string(got) != "local" {
		t.Fatal("existing Geo overwritten")
	}
	corrupt.Store(true)
	if _, err := fetchGeo(server.URL+"/", "", a.data, map[string]bool{"Country.mmdb": true, "geosite.dat": true}); err == nil {
		t.Fatal("bad digest accepted")
	}
	got, _ = os.ReadFile(country)
	if string(got) != "local" {
		t.Fatal("partial update")
	}
	if err := a.replaceGeo("/nonexistent-mihomo", []byte("{}"), changes{country: []byte("new")}); err == nil {
		t.Fatal("validation bypassed")
	}
	got, _ = os.ReadFile(country)
	if string(got) != "local" {
		t.Fatal("failed validation overwrote database")
	}
}

func TestIndependentUpgrades(t *testing.T) {
	for _, kind := range []string{"geo", "mihomo"} {
		args, e := workspaceArgs("/upgrade " + kind)
		if e != nil || strings.Join(args, " ") != "upgrade "+kind {
			t.Fatal(args, e)
		}
	}
	for _, tag := range []string{"v1.0.0", "v2.0.0"} {
		var calls int
		get := func(url string, _ downloadRoute, _ time.Duration, _ int64) ([]byte, http.Header, error) {
			calls++
			if !strings.HasSuffix(url, "/latest.json") {
				return nil, nil, errors.New("unexpected binary download")
			}
			return []byte(`{"tag_name":"` + tag + `"}`), nil, nil
		}
		u := coreUpdate{installed: "v2.0.0"}
		raw, e := u.download("https://example.org/", "latest", runtime.GOOS, runtime.GOARCH, "", get)
		if e != nil || raw != nil || calls != 1 {
			t.Fatal("redundant download or downgrade", e)
		}
	}
}

func TestSubscriptionResourceReuse(t *testing.T) {
	a := newApp(t.TempDir())
	s, e := a.subscriptions()
	if e != nil {
		t.Fatal(e)
	}
	core := filepath.Join(filepath.Dir(a.data), "mihomo")
	if e = save(core, []byte("#!/bin/sh\nexit 0\n")); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(core, 0700); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/geo/index.json":
			json.NewEncoder(w).Encode(object{"schema_version": 1, "files": object{"Country.mmdb": object{"sha256": digest([]byte("database"))}}})
		case "/geo/Country.mmdb":
			w.Write([]byte("database"))
		default:
			t.Error("unexpected resource download")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	t.Setenv("DOMINO_RESOURCE_BASE", server.URL)
	item := record{}
	item.put("kind", "subscription")
	raw := []byte(`{"proxies":[{"name":"A","type":"http","server":"192.0.2.10","port":8080}],"rules":["GEOIP,CN,DIRECT","MATCH,DIRECT"]}`)
	for i := 0; i < 3; i++ {
		if i == 2 {
			if e = os.Remove(filepath.Join(a.data, "Country.mmdb")); e != nil {
				t.Fatal(e)
			}
		}
		if e = a.prepareProfile(s, item, "https://example.invalid/profile", raw); e != nil {
			t.Fatal(e)
		}
		if calls.Load() != 2 {
			t.Fatal("unexpected request count", calls.Load())
		}
	}
}

func TestSubscriptionCoreRepair(t *testing.T) {
	fixture := os.Getenv("DOMINO_TEST_CORE")
	if fixture == "" {
		t.Skip("requires an isolated Mihomo fixture")
	}
	tag, e := installedCoreVersion(fixture)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(fixture)
	if e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	if _, e = z.Write(raw); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	suffix := runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOARCH == "amd64" {
		suffix += "-v1"
	}
	name := "mihomo-" + suffix + "-" + tag + ".gz"
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			w.Write([]byte(`{"proxies":[{"name":"A","type":"http","server":"192.0.2.10","port":8080}],"rules":["MATCH,DIRECT"]}`))
		case "/mihomo/latest.json":
			requests.Add(1)
			json.NewEncoder(w).Encode(object{"tag_name": tag, "assets": []any{object{"name": name, "browser_download_url": "https://" + r.Host + "/mihomo/" + name, "digest": "sha256:" + digest(b.Bytes())}}})
		case "/mihomo/" + name:
			requests.Add(1)
			w.Write(b.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	prior := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = prior }()
	t.Setenv("DOMINO_RESOURCE_BASE", server.URL)
	a := newApp(t.TempDir())
	if e = save(filepath.Join(a.data, "config.json"), []byte(`{"rules":["MATCH,DIRECT"]}`)); e != nil {
		t.Fatal(e)
	}
	s, e := a.subscriptions()
	if e != nil {
		t.Fatal(e)
	}
	item := record{}
	item.put("name", "demo")
	item.put("id", strings.Repeat("a", 32))
	item.put("kind", "subscription")
	item.put("url", server.URL+"/profile")
	s.items = []record{item}
	for i := 0; i < 2; i++ {
		if e = a.refresh(s, item, false); e != nil {
			t.Fatal(e)
		}
		if requests.Load() != 2 {
			t.Fatal("expected one index and one core request", requests.Load())
		}
	}
	if sum, e := fileHash(filepath.Join(filepath.Dir(a.data), "mihomo")); e != nil || sum != digest(raw) {
		t.Fatal("unexpected repaired core", e)
	}
}
