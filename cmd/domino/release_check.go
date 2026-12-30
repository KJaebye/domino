// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const catalogEndpoint = coreMirror + "catalog.json"
const releaseEndpoint = "https://api.github.com/repos/KJaebye/domino/releases/latest"
const maxReleaseBytes = 1 << 20
const releaseTTL = 6 * time.Hour

var errReleaseUnavailable = errors.New("invalid release metadata")
var errRateLimited = errors.New("rate limited")

type releaseHTTPError int

func (code releaseHTTPError) Error() string { return fmt.Sprintf("HTTP %d", int(code)) }

type releaseSource struct {
	endpoint  string
	transport http.RoundTripper
	viaProxy  bool
}

func releaseSources(base http.RoundTripper) []releaseSource {
	direct := base
	tr, ok := base.(*http.Transport)
	if ok {
		clone := tr.Clone()
		clone.Proxy = nil
		clone.DisableKeepAlives = true
		direct = clone
	}
	var sources []releaseSource
	for _, endpoint := range []string{catalogEndpoint, releaseEndpoint} {
		sources = append(sources, releaseSource{endpoint, direct, false})
		req, _ := http.NewRequest(http.MethodGet, endpoint, nil)
		if ok && tr.Proxy != nil {
			if proxy, err := tr.Proxy(req); err == nil && proxy != nil {
				sources = append(sources, releaseSource{endpoint, base, true})
			}
		}
	}
	return sources
}

func catalogRelease(data []byte) (stableRelease, error) {
	var catalog struct {
		Schema   int
		Projects []struct {
			ID, Latest string
			Versions   []struct {
				Version string
				Files   []struct {
					Name, Kind, SHA256 string
					Bytes              int64
				}
			}
		}
	}
	if json.Unmarshal(data, &catalog) != nil || catalog.Schema != 1 {
		return stableRelease{}, errReleaseUnavailable
	}
	var result stableRelease
	for _, p := range catalog.Projects {
		if p.ID != "domino" {
			continue
		}
		if result.Tag != "" || !stableVersion.MatchString("v"+p.Latest) {
			return stableRelease{}, errReleaseUnavailable
		}
		result.Tag = "v" + p.Latest
		for _, v := range p.Versions {
			if v.Version != p.Latest {
				continue
			}
			for _, f := range v.Files {
				if f.Name != "domino-runtime-"+p.Latest+".tar.gz" {
					continue
				}
				hash, err := hex.DecodeString(f.SHA256)
				if err != nil || len(hash) != 32 || f.Kind != "runtime" || f.Bytes <= 0 || f.Bytes > 128<<20 {
					return stableRelease{}, errReleaseUnavailable
				}
				result.Assets = append(result.Assets, releaseAsset{f.Name, "sha256:" + strings.ToLower(f.SHA256), f.Bytes})
			}
		}
	}
	if len(result.Assets) != 1 {
		return stableRelease{}, errReleaseUnavailable
	}
	return result, nil
}

func (s releaseSource) fetch(timeout time.Duration) (stableRelease, error) {
	client := http.Client{Transport: s.transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest(http.MethodGet, s.endpoint, nil)
	if err != nil {
		return stableRelease{}, errReleaseUnavailable
	}
	if s.endpoint == releaseEndpoint {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("User-Agent", "Domino/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return stableRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || (resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0") {
		return stableRelease{}, errRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return stableRelease{}, releaseHTTPError(resp.StatusCode)
	}
	if resp.ContentLength > maxReleaseBytes {
		return stableRelease{}, errReleaseUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBytes+1))
	if err != nil {
		return stableRelease{}, err
	}
	if len(data) > maxReleaseBytes {
		return stableRelease{}, errReleaseUnavailable
	}
	if s.endpoint == catalogEndpoint {
		return catalogRelease(data)
	}
	var release stableRelease
	if json.Unmarshal(data, &release) != nil || release.Prerelease == nil || release.Draft == nil || *release.Prerelease || *release.Draft || !stableVersion.MatchString(release.Tag) {
		return stableRelease{}, errReleaseUnavailable
	}
	return release, nil
}

type releaseCache struct {
	Tag     string
	Checked time.Time
}

func (a *app) findRelease(sources []releaseSource, startup bool) (stableRelease, error) {
	root := filepath.Join(a.home, ".cache")
	dir := filepath.Join(root, "domino")
	path := filepath.Join(dir, "release.json")
	safe := noLinks(root, dir, path) == nil
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Size() > 4096) {
		safe = false
	}
	var cache releaseCache
	// Cache only the notification. Installation must always use fresh asset metadata.
	if startup && safe && read(path, &cache) == nil && stableVersion.MatchString(cache.Tag) {
		age := time.Since(cache.Checked)
		if age >= 0 && age < releaseTTL {
			auto, err := a.autoUpgrade()
			if !newer(cache.Tag, version) || (err == nil && !auto) {
				return stableRelease{Tag: cache.Tag}, nil
			}
		}
	}
	budget := 15 * time.Second
	if startup {
		budget = 3 * time.Second
	}
	deadline := time.Now().Add(budget)
	var failures []string
	for i, s := range sources {
		timeout := time.Until(deadline) / time.Duration(len(sources)-i)
		// Allow a cold TLS connection to the mirror while reserving time for fallback.
		if startup && i == 0 && len(sources) > 1 {
			timeout = budget / 2
		}
		if timeout <= 0 {
			failures = append(failures, a.tr("timeout", "超时"))
			break
		}
		release, err := s.fetch(timeout)
		if err == nil {
			if safe {
				_ = saveJSON(path, releaseCache{release.Tag, time.Now().UTC()})
			}
			return release, nil
		}
		name := "GitHub"
		if s.endpoint == catalogEndpoint {
			name = a.tr("mirror", "镜像")
		}
		if s.viaProxy {
			name += a.tr(" via proxy", "代理")
		} else {
			name += a.tr(" direct", "直连")
		}
		reason := a.tr("connection failed", "连接失败")
		var status releaseHTTPError
		switch {
		case errors.Is(err, errRateLimited):
			reason = a.tr("rate limited", "请求限流")
		case errors.Is(err, context.DeadlineExceeded):
			reason = a.tr("timeout", "超时")
		case errors.Is(err, errReleaseUnavailable):
			reason = a.tr("invalid release metadata", "版本信息无效")
		case errors.As(err, &status):
			reason = status.Error()
		}
		failures = append(failures, name+" "+reason)
	}
	return stableRelease{}, errors.New(strings.Join(failures, ", "))
}
