// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var invalidSnapshot = errors.New("invalid or damaged source snapshot")

func snapshotMember(root, name string, files map[string]string) bool {
	if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || files[name] == "" {
		return false
	}
	_, err := containedPath(root, name)
	return err == nil
}
func snapshotCertificates(root string, v any, files map[string]string) error {
	switch item := v.(type) {
	case []any:
		for _, sub := range item {
			if e := snapshotCertificates(root, sub, files); e != nil {
				return e
			}
		}
	case map[string]any:
		for k, child := range item {
			if k == "certificate" || k == "private-key" {
				name := str(child)
				if name == "" || strings.Contains(name, "-----BEGIN") || k == "private-key" && strings.EqualFold(str(item["type"]), "wireguard") {
					continue
				}
				if !snapshotMember(root, name, files) {
					return invalidSnapshot
				}
			} else if e := snapshotCertificates(root, child, files); e != nil {
				return e
			}
		}
	}
	return nil
}

// Older caches can lack a source directory. An existing but invalid one
// must not be treated as an older cache.
func verifySource(root string) (record, error) {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.IsDir() {
		return nil, invalidSnapshot
	}
	metadata := filepath.Join(root, "metadata.json")
	if i, e := os.Lstat(metadata); e != nil || !i.Mode().IsRegular() || i.Size() > 2<<20 {
		return nil, invalidSnapshot
	}
	var meta record
	if read(metadata, &meta) != nil || string(meta["version"]) != "1" {
		return nil, invalidSnapshot
	}
	for k := range meta {
		switch k {
		case "version", "capture_kind", "origin_label", "captured_at", "parsed_digest", "snapshot_digest", "identity", "files", "original_path", "profile_id", "profile_name", "association":
		default:
			return nil, invalidSnapshot
		}
	}
	switch meta.text("capture_kind") {
	case "file", "subscription", "verge-profile", "verge-runtime", "runtime-snapshot", "legacy-runtime-snapshot":
	default:
		return nil, invalidSnapshot
	}
	if _, e := time.Parse(time.RFC3339Nano, meta.text("captured_at")); e != nil {
		return nil, invalidSnapshot
	}
	for _, k := range []string{"parsed_digest", "snapshot_digest", "identity"} {
		text := meta.text(k)
		if len(text) != 64 || text != strings.ToLower(text) {
			return nil, invalidSnapshot
		}
		if _, e := hex.DecodeString(text); e != nil {
			return nil, invalidSnapshot
		}
	}
	for _, k := range []string{"origin_label", "profile_id", "profile_name"} {
		if k != "origin_label" && meta[k] == nil {
			continue
		}
		if !validName(meta.text(k)) || strings.Contains(meta.text(k), "://") {
			return nil, invalidSnapshot
		}
	}
	if meta["association"] != nil && meta.text("association") != "index" && meta.text("association") != "selected-profile" {
		return nil, invalidSnapshot
	}
	if meta["original_path"] != nil {
		path := meta.text("original_path")
		if path == "" || strings.ContainsRune(path, 0) || strings.Contains(path, "://") {
			return nil, invalidSnapshot
		}
	}
	var files map[string]string
	if json.Unmarshal(meta["files"], &files) != nil || files["config.json"] == "" {
		return nil, invalidSnapshot
	}
	manifest, e := canonical(files)
	if e != nil || digest(manifest) != meta.text("snapshot_digest") {
		return nil, invalidSnapshot
	}
	seen := 0
	e = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || path == metadata {
			return nil
		}
		if !entry.Type().IsRegular() {
			return invalidSnapshot
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || files[rel] == "" {
			return invalidSnapshot
		}
		hash, err := fileHash(path)
		if err != nil || hash != files[rel] {
			return invalidSnapshot
		}
		seen++
		return nil
	})
	if e != nil || seen != len(files) {
		return nil, invalidSnapshot
	}
	var cfg map[string]any
	if read(filepath.Join(root, "config.json"), &cfg) != nil || cfg == nil || snapshotCertificates(root, cfg, files) != nil {
		return nil, invalidSnapshot
	}
	for _, key := range []string{"proxy-providers", "rule-providers"} {
		for _, raw := range mapping(cfg[key]) {
			provider := mapping(raw)
			if provider["type"] == "inline" {
				continue
			}
			name := str(provider["path"])
			if provider["type"] != "file" && provider["type"] != "http" || !snapshotMember(root, name, files) {
				return nil, invalidSnapshot
			}
			if key == "proxy-providers" {
				b, err := os.ReadFile(filepath.Join(root, name))
				if err != nil {
					return nil, invalidSnapshot
				}
				doc, err := document(b)
				if err != nil || sequence(doc["proxies"]) == nil || snapshotCertificates(root, map[string]any(doc), files) != nil {
					return nil, invalidSnapshot
				}
			}
		}
	}
	return meta, nil
}

func (s *subscriptions) subscriptionURL(item record) string {
	if u := item.text("url"); validURL(u) {
		return u
	}
	if !identifier.MatchString(item.text("revision")) {
		return ""
	}
	meta, err := verifySource(filepath.Join(s.cache(item), "source"))
	if err != nil || meta == nil {
		return ""
	}
	kind := meta.text("capture_kind")
	id := meta.text("profile_id")
	path := meta.text("original_path")
	if id == "" || !filepath.IsAbs(path) || kind != "verge-profile" && kind != "verge-runtime" {
		return ""
	}
	root := filepath.Dir(path)
	if kind == "verge-profile" {
		root = filepath.Dir(root)
	}
	index, err := vergeIndex(root)
	if err != nil {
		return ""
	}
	var entry map[string]any
	for _, v := range sequence(index["items"]) {
		candidate := mapping(v)
		if candidate["uid"] != id {
			continue
		}
		if entry != nil {
			return ""
		}
		entry = candidate
	}
	if entry["type"] != "remote" || !validURL(str(entry["url"])) {
		return ""
	}
	name := str(entry["file"])
	if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || strings.ContainsAny(name, "\\\x00") || name == ".." || strings.HasPrefix(name, "../") {
		return ""
	}
	if kind == "verge-profile" && filepath.Join(root, "profiles", name) != path {
		return ""
	}
	return str(entry["url"])
}
