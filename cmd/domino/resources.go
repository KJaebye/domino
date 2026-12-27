// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var geoNames = []string{"Country.mmdb", "geoip.metadb", "geoip.dat", "geosite.dat", "ASN.mmdb"}
var geoPattern = regexp.MustCompile("(?mi)(?:^|\\()\\s*(?:SRC-)?(GEOIP|GEOSITE|IP-ASN)\\s*,")

func geoRequirements(profile object, root string) map[string]bool {
	needed := map[string]bool{}
	scan := func(text string) {
		for _, m := range geoPattern.FindAllStringSubmatch(text, -1) {
			switch strings.ToUpper(m[1]) {
			case "GEOIP":
				if profile["geodata-mode"] == true {
					needed["geoip.dat"] = true
				} else {
					needed["Country.mmdb"] = true
				}
			case "GEOSITE":
				needed["geosite.dat"] = true
			case "IP-ASN":
				needed["ASN.mmdb"] = true
			}
		}
	}
	add := func(v any) {
		for _, line := range sequence(v) {
			scan(str(line))
		}
	}
	add(profile["rules"])
	for _, rules := range mapping(profile["sub-rules"]) {
		add(rules)
	}
	for _, data := range mapping(profile["rule-providers"]) {
		p := mapping(data)
		add(p["payload"])
		if p["format"] == "mrs" || str(p["path"]) == "" {
			continue
		}
		path, e := localFile(root, str(p["path"]))
		if e != nil {
			continue
		}
		info, e := os.Stat(path)
		if e != nil || info.Size() >= 8<<20 {
			continue
		}
		b, e := os.ReadFile(path)
		if e != nil {
			continue
		}
		if p["format"] == "text" {
			scan(string(b))
		} else if doc, e := document(b); e == nil {
			add(doc["payload"])
		}
	}
	return needed
}

func resourceRoots(dir string, online bool, settings ...options) []string {
	var dirs []string
	if !online {
		dirs = append(dirs, dir)
		if filepath.Base(dir) == "profiles" {
			parent := filepath.Dir(dir)
			if info, err := os.Lstat(filepath.Join(parent, "profiles.yaml")); err == nil && info.Mode().IsRegular() {
				dirs = append(dirs, parent)
			}
		}
	}
	if len(settings) > 0 {
		for _, extra := range strings.Split(settings[0]["resource-dir"], "\n") {
			if extra != "" {
				dirs = append(dirs, extra)
			}
		}
	}
	return dirs
}
func (a *app) copyGeo(profile object, root, dir string, online bool, settings ...options) error {
	needed := geoRequirements(profile, root)
	roots := append(resourceRoots(dir, online, settings...), a.data)
	base, err := a.resourceBase()
	if err != nil {
		return err
	}
	if base != "" {
		proxy := ""
		if len(settings) > 0 {
			proxy = settings[0]["local-proxy"]
		}
		return mirrorGeo(profile, needed, roots, root, base+"geo/", proxy)
	}
	// Older Banyan subscriptions can contain Geo rules without download
	// locations. Keep explicit subscription choices, including partial maps.
	if len(needed) != 0 {
		raw, exists := profile["geox-url"]
		urls := mapping(raw)
		if !exists {
			urls = make(map[string]any)
			profile["geox-url"] = urls
		}
		if urls != nil {
			for key, file := range map[string]string{"geosite": "geosite.dat", "mmdb": "Country.mmdb", "geoip": "geoip.dat"} {
				if _, set := urls[key]; !set {
					urls[key] = "https://downloads.oetree.cc/geo/" + file
				}
			}
		}
	}
	for _, name := range geoNames {
		if !needed[name] {
			continue
		}
		path, e := resourcePath(roots, name)
		if e != nil {
			return fmt.Errorf("missing Geo database %s; specify --resource-dir", name)
		}
		if e = copyFile(path, filepath.Join(root, name), 0600); e != nil {
			return e
		}
	}
	return nil
}

var unsafeResource = errors.New("invalid local profile resource path")

func containedPath(root, name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.Contains(name, "://") {
		return "", unsafeResource
	}
	base, e := filepath.Abs(root)
	if e != nil {
		return "", e
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, name)
	}
	rel, e := filepath.Rel(base, path)
	if e != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", unsafeResource
	}
	if e = noLinks(base); e != nil {
		return "", unsafeResource
	}
	current := base
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		if e = noLinks(current); e != nil {
			return "", unsafeResource
		}
	}
	return current, nil
}

func validResourceURL(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || !validURL(raw) || strings.ContainsAny(raw, "?#") || strings.ContainsAny(u.Path, "\\\x00") {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}
func (a *app) resourceBase() (string, error) {
	base, set := os.LookupEnv("DOMINO_RESOURCE_BASE")
	if !set {
		var cfg struct {
			Base string `json:"resource_base"`
		}
		if err := read(filepath.Join(a.prefs, "downloads.json"), &cfg); err != nil && !os.IsNotExist(err) {
			return "", errors.New("invalid resource settings")
		}
		base = cfg.Base
	}
	if base == "" {
		return "", nil
	}
	if !validResourceURL(base) {
		return "", errors.New("invalid HTTPS resource directory")
	}
	return strings.TrimRight(base, "/") + "/", nil
}
func allowedCoreURL(raw, base, tag, name string) bool {
	if base == "" {
		return raw == "https://github.com/MetaCubeX/mihomo/releases/download/"+tag+"/"+name
	}
	return validResourceURL(raw) && strings.HasPrefix(raw, base+"mihomo/")
}
func mirrorGeo(profile object, needed map[string]bool, roots []string, root, base, proxy string) error {
	profile["geox-url"] = map[string]any{"geoip": base + "geoip.dat", "mmdb": base + "Country.mmdb", "geosite": base + "geosite.dat", "asn": base + "ASN.mmdb"}
	if len(needed) == 0 {
		return nil
	}
	b, _, e := downloadVia(base+"index.json", proxy, 45*time.Second)
	if e != nil {
		return e
	}
	var index struct {
		Schema int `json:"schema_version"`
		Files  map[string]struct{ SHA256 string }
	}
	if json.Unmarshal(b, &index) != nil || index.Schema != 1 || index.Files == nil {
		return errors.New("invalid Geo resource index")
	}
	for _, name := range geoNames {
		if !needed[name] {
			continue
		}
		expected := index.Files[name].SHA256
		if len(expected) != 64 || strings.Trim(expected, "0123456789abcdef") != "" {
			return errors.New("missing Geo resource digest")
		}
		dst := filepath.Join(root, name)
		if path, e := resourcePath(roots, name); e == nil {
			if sum, e := fileHash(path); e == nil && sum == expected {
				if e = copyFile(path, dst, 0600); e != nil {
					return e
				}
				if sum, e = fileHash(dst); e == nil && sum == expected {
					continue
				}
				os.Remove(dst)
				return errors.New("Geo resource changed while copying")
			}
		}
		data, _, e := downloadLimited(base+name, proxy, 3*time.Minute, 128<<20)
		if e != nil {
			return e
		}
		if digest(data) != expected {
			return errors.New("Geo resource digest mismatch")
		}
		if e = save(dst, data); e != nil {
			return e
		}
	}
	return nil
}
