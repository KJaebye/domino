// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const geoUpstream = "https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/"

type geoIndex struct {
	Schema int `json:"schema_version"`
	Files  map[string]struct{ SHA256 string }
}

// Callers pass only missing resources, or all installed ones for an explicit
// upgrade. Do not even request the index for a cache hit.
func fetchGeo(base, proxy, root string, wanted map[string]bool) (changes, error) {
	out := changes{}
	if len(wanted) == 0 {
		return out, nil
	}
	mirror := base
	if mirror == "" {
		mirror = coreMirror
	}
	routes := mirrorRoutes(mirror, proxy)
	var index geoIndex
	var err error
	for len(routes) > 0 {
		var b []byte
		b, _, err = downloadWithRoute(mirror+"geo/index.json", routes[0], 15*time.Second, 4<<20)
		if err == nil {
			index = geoIndex{}
			if json.Unmarshal(b, &index) == nil && index.Schema == 1 && index.Files != nil {
				break
			}
			err = errors.New("invalid Geo resource index")
		}
		routes = routes[1:]
	}
	if err != nil && base != "" {
		return nil, err
	}
	for _, name := range geoNames {
		if !wanted[name] {
			continue
		}
		dest := filepath.Join(root, name)
		current := ""
		if p, e := localFile(root, name); e == nil {
			current, e = fileHash(p)
			if e != nil {
				return nil, e
			}
		} else if !os.IsNotExist(e) {
			return nil, e
		}
		var data []byte
		err = errors.New("missing Geo resource digest")
		for _, route := range routes {
			data, err = geoAsset(mirror+"geo/"+name, index.Files[name].SHA256, current, route)
			if err == nil {
				break
			}
		}
		if err != nil && base == "" {
			asset := strings.ToLower(name)
			if name == "ASN.mmdb" {
				asset = "GeoLite2-ASN.mmdb"
			}
			url := geoUpstream + asset
			sum, _, e := downloadLimited(url+".sha256sum", proxy, 30*time.Second, 1024)
			fields := strings.Fields(string(sum))
			if e == nil && len(fields) > 0 {
				data, err = geoAsset(url, fields[0], current, downloadRoute{proxy: proxy})
			}
		}
		if err != nil {
			return nil, fmt.Errorf("Geo %s: %w", name, err)
		}
		if data != nil {
			out[dest] = data
		}
	}
	return out, nil
}
func geoAsset(url, expected, current string, route downloadRoute) ([]byte, error) {
	if len(expected) != 64 || strings.Trim(expected, "0123456789abcdef") != "" {
		return nil, errors.New("missing Geo resource digest")
	}
	if current == expected {
		return nil, nil
	}
	b, _, err := downloadWithRoute(url, route, 3*time.Minute, 128<<20)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || digest(b) != expected {
		return nil, errors.New("Geo resource digest mismatch")
	}
	return b, nil
}
