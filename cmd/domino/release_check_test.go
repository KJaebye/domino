// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const catalogFixture = `{"schema":1,"projects":[{"id":"domino","latest":"99.0.0","versions":[{"version":"99.0.0","files":[{"name":"domino-runtime-99.0.0.tar.gz","kind":"runtime","bytes":42,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}]}]}`

func catalogResponse() *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(catalogFixture))}
}

func TestReleaseCatalog(t *testing.T) {
	r, err := catalogRelease([]byte(catalogFixture))
	if err != nil || r.Tag != "v99.0.0" || r.Assets[0].Size != 42 || r.Assets[0].Digest != "sha256:"+strings.Repeat("a", 64) {
		t.Fatal(r, err)
	}
	for _, bad := range []string{"{}", strings.Replace(catalogFixture, "99.0.0", "99.0.0-rc", 1), strings.Replace(catalogFixture, "99.0.0", "98.0.0", 1), strings.Replace(catalogFixture, "aaaa", "xaaa", 1), strings.Replace(catalogFixture, "42", "0", 1), strings.Replace(catalogFixture, "domino", "other", 1)} {
		if _, e := catalogRelease([]byte(bad)); e == nil {
			t.Fatal("bad catalog accepted")
		}
	}
}
func TestReleaseRoutes(t *testing.T) {
	proxy, _ := url.Parse("http://127.0.0.1:17897")
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	routes := releaseSources(tr)
	if len(routes) != 4 {
		t.Fatal(routes)
	}
	for i, s := range routes {
		if (i < 2) != (s.endpoint == catalogEndpoint) || (i%2 == 1) != s.viaProxy || (s.transport.(*http.Transport).Proxy != nil) != s.viaProxy {
			t.Fatal(i)
		}
	}
	tr.Proxy = func(r *http.Request) (*url.URL, error) {
		if r.URL.String() == releaseEndpoint {
			return nil, nil
		}
		return proxy, nil
	}
	if len(releaseSources(tr)) != 3 {
		t.Fatal("NO_PROXY ignored")
	}
	for success := 0; success <= 4; success++ {
		a := newApp(t.TempDir())
		a.zh = false
		count := 0
		for i := range routes {
			idx := i
			routes[i].transport = releaseFixture(func(req *http.Request) (*http.Response, error) {
				if count != idx {
					t.Fatal("wrong order")
				}
				count++
				if success == idx {
					if idx < 2 {
						return catalogResponse(), nil
					}
					return releaseReply(t, nextRelease)(req)
				}
				if idx == 0 {
					return nil, context.DeadlineExceeded
				}
				if idx == 1 {
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 403, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}, Body: http.NoBody}, nil
			})
		}
		r, err := a.findRelease(routes, false)
		if success < 4 {
			if err != nil || r.Tag != "v99.0.0" || count != success+1 {
				t.Fatal(count, r, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "rate limited") || !strings.Contains(err.Error(), "timeout") {
			t.Fatal(err)
		}
	}
}
func TestReleaseCache(t *testing.T) {
	a := newApp(t.TempDir())
	path := filepath.Join(a.home, ".cache/domino/release.json")
	calls := 0
	sources := []releaseSource{{endpoint: catalogEndpoint, transport: releaseFixture(func(*http.Request) (*http.Response, error) { calls++; return catalogResponse(), nil })}}
	check := func(startup bool, want int) {
		t.Helper()
		r, err := a.findRelease(sources, startup)
		if err != nil || r.Tag != "v99.0.0" || calls != want {
			t.Fatal(calls, err)
		}
	}
	check(true, 1)
	check(true, 1)
	check(false, 2)
	for i, d := range []time.Duration{-releaseTTL, time.Hour} {
		if err := saveJSON(path, releaseCache{"v1.0.0", time.Now().Add(d)}); err != nil {
			t.Fatal(err)
		}
		check(true, i+3)
	}
	if err := save(path, []byte("invalid")); err != nil {
		t.Fatal(err)
	}
	check(true, 5)
	if err := a.upgrade([]string{"auto", "on"}); err != nil {
		t.Fatal(err)
	}
	check(true, 6)
}
