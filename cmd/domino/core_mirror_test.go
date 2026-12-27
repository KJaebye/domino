// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoreMirror(t *testing.T) {
	tag := "v1.2.3"
	platform := runtime.GOOS + "-" + runtime.GOARCH
	suffix := platform
	if runtime.GOARCH == "amd64" {
		suffix += "-v1"
	}
	name := "mihomo-" + suffix + "-" + tag + ".gz"
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	compress := func(b []byte) []byte {
		var buf bytes.Buffer
		w, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		w.Write(b)
		w.Close()
		return buf.Bytes()
	}
	good := compress(raw)
	hash := "sha256:" + digest(good)
	for _, failure := range []string{"", "offline", "bad-json", "wrong-tag", "bad-url", "digest", "arch", "draft", "private", "both", "proxy", "asset-proxy"} {
		t.Run("failure-"+failure, func(t *testing.T) {
			calls := 0
			github := false
			var routes []string
			fetch := func(url string, route downloadRoute, _ time.Duration, _ int64) ([]byte, http.Header, error) {
				calls++
				if route.direct {
					routes = append(routes, "direct")
					if !strings.HasPrefix(url, coreMirror) || route.proxy != "" {
						t.Fatal("unexpected direct access")
					}
					if failure == "proxy" || failure == "asset-proxy" && strings.HasSuffix(url, ".gz") {
						return nil, nil, errors.New("direct failure")
					}
				} else {
					routes = append(routes, "proxy")
				}
				if !route.direct && route.proxy != "proxy" {
					t.Fatal("lost proxy")
				}
				mirror := strings.HasPrefix(url, coreMirror) || strings.HasPrefix(url, "https://example.org/")
				github = github || !mirror
				if failure == "both" || failure == "private" || mirror && failure == "offline" {
					return nil, nil, errors.New("offline")
				}
				data := good
				sum := hash
				asset := "https://github.com/MetaCubeX/mihomo/releases/download/" + tag + "/" + name
				index := "https://api.github.com/repos/MetaCubeX/mihomo/releases/tags/" + tag
				version := tag
				if mirror {
					index = coreMirror + "mihomo/" + tag + ".json"
					asset = coreMirror + "mihomo/" + tag + "/" + platform + ".gz"
					switch failure {
					case "bad-json":
						return []byte("{"), nil, nil
					case "wrong-tag":
						version = "v1.2.4"
					case "bad-url":
						asset = coreMirror + "mihomo/other.gz"
					case "digest":
						sum = "sha256:" + digest(nil)
					case "arch":
						data = compress([]byte("not an executable"))
						sum = "sha256:" + digest(data)
					}
				}
				if url == index {
					return []byte(fmt.Sprintf(`{"tag_name":%q,"draft":%t,"assets":[{"name":%q,"digest":%q,"browser_download_url":%q}]}`, version, mirror && failure == "draft", name, sum, asset)), nil, nil
				}
				if url != asset || mirror && failure == "bad-url" {
					t.Fatal(url)
				}
				return data, nil, nil
			}
			base := ""
			if failure == "private" {
				base = "https://example.org/"
			}
			got, err := fetchCore(base, tag, runtime.GOOS, runtime.GOARCH, "proxy", fetch)
			want := map[string]string{"": "direct direct", "proxy": "direct proxy proxy", "asset-proxy": "direct direct proxy proxy", "private": "proxy", "both": "direct proxy proxy", "digest": "direct direct proxy proxy proxy proxy"}[failure]
			if want != "" && strings.Join(routes, " ") != want {
				t.Fatal(routes)
			}
			if failure == "private" || failure == "both" {
				if err == nil || calls != map[string]int{"private": 1, "both": 3}[failure] || github != (failure == "both") {
					t.Fatal(calls, github, err)
				}
				return
			}
			if err != nil || !bytes.Equal(got, raw) || github != (failure != "" && failure != "proxy" && failure != "asset-proxy") {
				t.Fatal(calls, github, err)
			}
		})
	}
}

// Run explicitly against the public endpoints on each target OS.
func TestCoreMirrorLive(t *testing.T) {
	old := os.Getenv("DOMINO_TEST_MIHOMO_FALLBACK")
	if old == "" {
		t.Skip("requires an upstream tag outside mirror retention")
	}
	for _, tag := range []string{"latest", old} {
		t.Run(tag, func(t *testing.T) {
			var hosts []string
			raw, err := fetchCore("", tag, runtime.GOOS, runtime.GOARCH, "", func(u string, route downloadRoute, d time.Duration, l int64) ([]byte, http.Header, error) {
				host := strings.Split(u, "/")[2]
				hosts = append(hosts, host)
				t.Log(host, "direct", route.direct)
				return downloadWithRoute(u, route, d, l)
			})
			if err != nil {
				t.Fatal(err)
			}
			want := "downloads.oetree.cc downloads.oetree.cc"
			if tag == old {
				want = strings.Repeat("downloads.oetree.cc ", len(mirrorRoutes(coreMirror, ""))) + "api.github.com github.com"
			}
			if strings.Join(hosts, " ") != want {
				t.Fatal(hosts)
			}
			path := filepath.Join(t.TempDir(), "mihomo")
			if err = os.WriteFile(path, raw, 0700); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(path, "-v").CombinedOutput()
			if err != nil || !bytes.Contains(out, []byte("Mihomo")) || tag == old && !bytes.Contains(out, []byte(old)) {
				t.Fatal(err, string(out))
			}
			t.Log(strings.Split(string(out), "\n")[0])
		})
	}
}

// Reject direct connections to the mirror, but allow a loopback CONNECT
// proxy to reach it. Keep public TLS verification enabled end to end.
func TestCoreMirrorProxyLive(t *testing.T) {
	if os.Getenv("DOMINO_TEST_MIHOMO_FALLBACK") == "" {
		t.Skip("requires network")
	}
	var direct, proxied atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "downloads.oetree.cc:443" {
			http.Error(w, "unexpected destination", 403)
			return
		}
		upstream, err := net.DialTimeout("tcp", r.Host, 6*time.Second)
		if err != nil {
			http.Error(w, "connection failed", 502)
			return
		}
		defer upstream.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		proxied.Add(1)
		io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go io.Copy(upstream, client)
		io.Copy(client, upstream)
	}))
	defer server.Close()
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	tr := original.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "downloads.oetree.cc:443" {
			direct.Add(1)
			return nil, errors.New("direct unavailable")
		}
		if addr != server.Listener.Addr().String() {
			return nil, errors.New("unexpected host")
		}
		return new(net.Dialer).DialContext(ctx, network, addr)
	}
	http.DefaultTransport = tr
	raw, err := fetchCore("", "latest", runtime.GOOS, runtime.GOARCH, server.URL, downloadWithRoute)
	if err != nil || len(raw) == 0 || direct.Load() != 1 || proxied.Load() != 2 {
		t.Fatal(err, direct.Load(), proxied.Load())
	}
	t.Log("direct attempts", direct.Load(), "successful CONNECT tunnels", proxied.Load())
}
