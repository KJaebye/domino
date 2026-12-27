// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/santhosh-tekuri/jsonschema/v5"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

func validateInput(definition object, p object) error {
	data, err := json.Marshal(definition["parameters"])
	if err != nil {
		return err
	}
	schema, err := jsonschema.CompileString("domino.json", string(data))
	if err != nil {
		return err
	}
	return schema.Validate(map[string]any(p))
}
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
func (a *app) agentBundle(op string, p object) (object, error) {
	if op == "bundle.export" {
		args := []string{}
		for _, key := range names(p) {
			args = append(args, "--"+strings.ReplaceAll(key, "_", "-"), fmt.Sprint(p[key]))
		}
		if err := a.export(args); err != nil {
			return nil, err
		}
		path := a.expand(str(p["output"]))
		hash, err := fileHash(path)
		system := str(p["system"])
		if system == "" {
			system = "linux"
		}
		return object{"output": path, "bundle_sha256": hash, "arch": p["arch"], "system": system, "version": version}, err
	}
	path := a.expand(str(p["bundle"]))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("bundle must be a private file")
	}
	dir, err := os.MkdirTemp("", "domino-verified-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	private := filepath.Join(dir, "bundle.tar.gz")
	if err = copyFile(path, private, 0600); err != nil {
		return nil, err
	}
	hash, err := fileHash(private)
	if err != nil || hash != p["bundle_sha256"] {
		return nil, errors.New("bundle digest mismatch")
	}
	if err = a.install([]string{"--batch", "--bundle", private}); err != nil {
		return nil, err
	}
	return a.statusJSON(false)
}
func (a *app) agentProfiles(data any) (any, error) {
	result, ok := data.(map[string]any)
	if !ok {
		return nil, errors.New("invalid profile response")
	}
	s, err := a.subscriptions()
	if err != nil {
		return nil, err
	}
	for _, v := range sequence(result["configs"]) {
		row := mapping(v)
		if row == nil {
			continue
		}
		row["id"] = s.find(str(row["name"])).text("id")
	}
	result["active_id"] = nil
	if s.active != "" {
		result["active_id"] = s.active
	}
	return result, nil
}

var errPreviewProfileMissing = errors.New("profile not found")

func (a *app) preview(op string, p object, write bool) (bool, error) {
	if !write {
		return false, nil
	}
	switch op {
	case "service.rollback":
		dir, e := a.backupDirectory(str(p["backup"]))
		if e != nil {
			return false, e
		}
		if info, err := os.Stat(filepath.Join(dir, "runtime", "cli", "domino")); err == nil && info.Mode().IsRegular() {
			return true, nil
		}
		_, e = a.loadSnapshot(dir)
		return e == nil, e
	case "shell.on", "shell.off":
		enabled, _, e := a.readShellPolicy(strings.TrimPrefix(op, "shell."))
		return enabled != (op == "shell.on"), e
	case "service.install", "deployment.apply":
		path := a.expand(str(p["bundle"]))
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return false, errUsage
		}
		root, e := os.MkdirTemp("", "domino-preview-")
		if e != nil {
			return false, e
		}
		defer os.RemoveAll(root)
		temp := filepath.Join(root, "input.tar.gz")
		if e = copyFile(path, temp, 0600); e != nil {
			return false, e
		}
		hash, e := fileHash(temp)
		if e != nil || hash != p["bundle_sha256"] {
			return false, errUsage
		}
		f, e := os.Open(temp)
		if e != nil {
			return false, e
		}
		defer f.Close()
		stage := filepath.Join(root, "stage")
		if e = unpack(f, stage); e != nil {
			return false, e
		}
		return true, a.stage(stage, options{})
	case "rules.add", "rules.remove":
		rule := str(p["rule"])
		rules, e := a.customRules()
		if e != nil {
			return false, e
		}
		found := false
		next := []string{}
		for _, v := range rules {
			if v == rule {
				found = true
			} else {
				next = append(next, v)
			}
		}
		if op == "rules.add" {
			if found {
				return false, nil
			}
			next = append([]string{rule}, next...)
		} else if !found {
			return false, errUsage
		}
		var cfg record
		if e = read(filepath.Join(a.data, "config.json"), &cfg); e != nil || cfg == nil {
			return false, errUsage
		}
		var base []string
		if e = read(filepath.Join(a.data, "rules-base.json"), &base); os.IsNotExist(e) {
			if cfg["rules"] != nil {
				e = json.Unmarshal(cfg["rules"], &base)
			} else {
				e = nil
			}
		}
		if e != nil {
			return false, e
		}
		cfg["rules"], _ = json.Marshal(combineRules(next, base))
		b, e := json.Marshal(cfg)
		if e != nil {
			return false, e
		}
		return true, a.validate(b)
	case "mode.set", "log-level.set", "nodes.select":
		c, e := a.connect()
		if e != nil {
			return false, e
		}
		defer c.client.CloseIdleConnections()
		if op == "nodes.select" {
			var live struct{ Proxies map[string]proxy }
			if e = c.request("GET", "/proxies", nil, &live); e != nil {
				return false, e
			}
			g := live.Proxies[str(p["group"])]
			for _, n := range g.All {
				if n == p["node"] && selectable(g.Type) {
					return g.Now == nil || *g.Now != n, nil
				}
			}
			return false, errUsage
		}
		var live record
		if e = c.request("GET", "/configs", nil, &live); e != nil {
			return false, e
		}
		return live.text(strings.TrimSuffix(op, ".set")) != p["value"], nil
	}
	if strings.HasPrefix(op, "configs.") && op != "configs.update_all" {
		s, e := a.subscriptions()
		if e != nil {
			return false, e
		}
		item := s.find(str(p["name"]))
		if p["id"] != nil {
			for _, v := range s.items {
				if v.text("id") == p["id"] {
					item = v
					break
				}
			}
		}
		if op == "configs.add" {
			if item != nil || !validURL(str(p["url"])) || !validName(str(p["name"])) {
				return false, errUsage
			}
			return true, nil
		}
		if item == nil {
			return false, errPreviewProfileMissing
		}
		if op == "configs.remove" && item.text("id") == s.active {
			return false, errUsage
		}
		if op == "configs.rename" && s.find(str(p["new_name"])) != nil {
			return false, errUsage
		}
		if op == "configs.set-url" && !validURL(str(p["url"])) {
			return false, errUsage
		}
	}
	return true, nil
}

// Version 1 journals used compact, sorted, ASCII-only JSON. Keep completed
// writes replayable across a CLI upgrade, including non-ASCII profile names.
func legacyFingerprint(op, target string, params object) string {
	b, e := canonical([]any{op, target, "domino", params})
	if e != nil {
		return ""
	}
	var out strings.Builder
	for _, r := range string(b) {
		switch {
		case r < 127:
			out.WriteRune(r)
		case r <= 65535:
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", hi, lo)
		}
	}
	return digest([]byte(out.String()))
}
