// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var identifier = regexp.MustCompile("^[0-9a-f]{32}$")

func validName(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= 100 && strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0
}
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && strings.IndexFunc(raw, unicode.IsSpace) < 0
}

func noLinks(paths ...string) error {
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unexpected symlink in profile storage")
		}
	}
	return nil
}

type record map[string]json.RawMessage

func (r record) text(key string) string {
	var s string
	json.Unmarshal(r[key], &s)
	return s
}
func (r record) put(key, value string) { r[key], _ = json.Marshal(value) }

func checkRecords(items []record) error {
	ids, names := map[string]bool{}, map[string]bool{}
	for _, item := range items {
		id, name, kind := item.text("id"), item.text("name"), item.text("kind")
		if !identifier.MatchString(id) || !validName(name) || ids[id] || names[name] || (kind != "snapshot" && kind != "subscription") {
			return errors.New("invalid profile registry")
		}
		ids[id], names[name] = true, true
		if rev := item["revision"]; rev != nil && string(rev) != "null" && !identifier.MatchString(item.text("revision")) {
			return errors.New("invalid cache revision")
		}
		if item["url"] != nil && !validURL(item.text("url")) {
			return errors.New("invalid subscription URL")
		}
	}
	return nil
}

func (a *app) editProfile(command string, args []string) error {
	var values []string
	machine := false
	raw := ""
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		switch arg {
		case "--json":
			machine = true
		case "--url":
			if len(args) == 0 || raw != "" || command != "add" && command != "set-url" {
				return errUsage
			}
			raw = args[0]
			args = args[1:]
		default:
			if strings.HasPrefix(arg, "-") {
				return errUsage
			}
			values = append(values, arg)
		}
	}
	required := 1
	if command == "rename" {
		required = 2
	}
	if len(values) != required {
		return errUsage
	}
	if command == "add" || command == "set-url" {
		if raw == "" {
			var err error
			raw, err = promptSecret(a.tr("Subscription URL: ", "订阅地址："))
			if err != nil {
				return err
			}
		}
		if !validURL(raw) {
			return errors.New(a.tr("An HTTPS subscription URL without credentials is required", "请使用不含用户名和密码的 HTTPS 订阅地址"))
		}
	}
	for _, value := range values {
		if !validName(value) {
			return errors.New("invalid profile name")
		}
	}
	if err := os.MkdirAll(filepath.Join(a.home, ".local/share"), 0700); err != nil {
		return err
	}
	return a.locked(func() error {
		if err := a.updateRegistry(command, values, raw); err != nil {
			return err
		}
		if machine {
			return a.list(true)
		}
		fmt.Println("✓", command, clean(strings.Join(values, " → ")))
		return nil
	})
}

func (a *app) updateRegistry(command string, values []string, raw string) error {
	dir := filepath.Join(a.prefs, "subscriptions")
	path := filepath.Join(dir, "index.json")
	if err := noLinks(a.prefs, dir, path); err != nil {
		return err
	}
	var root record
	if err := read(path, &root); os.IsNotExist(err) {
		root = record{"schema": json.RawMessage("1"), "items": json.RawMessage("[]")}
	} else if err != nil {
		return err
	}
	var items []record
	if string(root["schema"]) != "1" || json.Unmarshal(root["items"], &items) != nil || items == nil {
		return errors.New("unsupported profile registry")
	}
	if err := checkRecords(items); err != nil {
		return err
	}
	index := -1
	for i, item := range items {
		if item.text("name") == values[0] {
			index = i
		}
		if command == "rename" && item.text("name") == values[1] {
			return errors.New("profile name already exists")
		}
	}
	if command != "add" && index < 0 {
		return errors.New(a.tr("Profile not found", "未找到配置"))
	}
	var cache string
	switch command {
	case "add":
		if index >= 0 {
			return errors.New("profile name already exists")
		}
		id := make([]byte, 16)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		id[6] = id[6]&15 | 64
		id[8] = id[8]&63 | 128
		item := record{}
		item.put("id", hex.EncodeToString(id))
		item.put("kind", "subscription")
		item.put("name", values[0])
		item.put("url", raw)
		items = append(items, item)
	case "rename":
		items[index].put("name", values[1])
	case "set-url":
		item := items[index]
		item.put("url", raw)
		item.put("kind", "subscription")
		for _, key := range []string{"revision", "updated_at", "node_count", "group_count", "usage", "usage_checked_at", "usage_error"} {
			delete(item, key)
		}
	case "remove":
		var marker struct{ ID string }
		if err := read(filepath.Join(a.data, "subscription.json"), &marker); err != nil && !os.IsNotExist(err) {
			return err
		}
		if marker.ID == items[index].text("id") {
			return errors.New(a.tr("Switch profiles before removing the current one", "请先切换到其他配置"))
		}
		revision := items[index].text("revision")
		items = append(items[:index], items[index+1:]...)
		for _, item := range items {
			if item.text("revision") == revision {
				revision = ""
			}
		}
		if revision != "" {
			cache = filepath.Join(dir, "cache", revision)
			if err := noLinks(filepath.Dir(cache), cache); err != nil {
				return err
			}
		}
	default:
		return errors.New("unknown profile operation")
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return err
	}
	root["items"] = encoded
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	if err = save(path, data); err != nil {
		return err
	}
	if cache != "" {
		if err = os.RemoveAll(cache); err != nil {
			fmt.Fprintln(os.Stderr, "Profile removed, cache cleanup failed")
		}
	}
	return nil
}
