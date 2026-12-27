// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type subscriptions struct {
	index  string
	header record
	items  []record
	active string
}

func (a *app) subscriptions() (*subscriptions, error) {
	s := &subscriptions{index: filepath.Join(a.prefs, "subscriptions/index.json")}
	if err := noLinks(filepath.Dir(a.prefs), a.prefs, filepath.Dir(s.index), s.index, filepath.Join(a.prefs, "subscriptions/cache")); err != nil {
		return nil, err
	}
	if err := read(s.index, &s.header); os.IsNotExist(err) {
		s.header = record{"schema": json.RawMessage("1"), "items": json.RawMessage("[]")}
	} else if err != nil {
		return nil, err
	}
	if string(s.header["schema"]) != "1" || json.Unmarshal(s.header["items"], &s.items) != nil || s.items == nil {
		return nil, errors.New("invalid profile registry")
	}
	if err := checkRecords(s.items); err != nil {
		return nil, err
	}
	var marker entryID
	if err := read(filepath.Join(a.data, "subscription.json"), &marker); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	s.active = marker.ID
	return s, nil
}
func (s *subscriptions) encode() ([]byte, error) {
	if err := checkRecords(s.items); err != nil {
		return nil, err
	}
	b, err := json.Marshal(s.items)
	if err != nil {
		return nil, err
	}
	s.header["items"] = b
	return json.MarshalIndent(s.header, "", "  ")
}
func (s *subscriptions) save() error {
	b, err := s.encode()
	if err != nil {
		return err
	}
	return save(s.index, b)
}
func (s *subscriptions) find(name string) record {
	for _, item := range s.items {
		if item.text("name") == name {
			return item
		}
	}
	return nil
}
func (s *subscriptions) cache(item record) string {
	return filepath.Join(filepath.Dir(s.index), "cache", item.text("revision"))
}
func parseUsage(value string) map[string]uint64 {
	if len(value) > 8192 {
		return nil
	}
	counters := map[string]uint64{}
	for _, field := range strings.Split(value, ";") {
		key, text, ok := strings.Cut(field, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		text = strings.TrimSpace(text)
		switch key {
		case "upload", "download", "total", "expire":
		default:
			continue
		}
		if !ok || len(text) == 0 || len(text) > 20 || strings.Trim(text, "0123456789") != "" {
			if key == "expire" {
				continue
			}
			return nil
		}
		n, err := strconv.ParseUint(text, 10, 64)
		if _, dup := counters[key]; dup || err != nil {
			return nil
		}
		counters[key] = n
	}
	for _, key := range []string{"upload", "download", "total"} {
		if _, ok := counters[key]; !ok {
			return nil
		}
	}
	return counters
}
func usageHeader(item record, value string) {
	item.put("usage_checked_at", time.Now().UTC().Format(time.RFC3339))
	delete(item, "usage_error")
	item["usage"], _ = json.Marshal(parseUsage(value))
}
func (s *subscriptions) refreshUsage(fetch func(string) (string, error)) error {
	type response struct {
		value string
		err   error
	}
	memo := map[string]response{}
	for _, item := range s.items {
		raw := s.subscriptionURL(item)
		if raw == "" {
			item.put("usage_error", "no_subscription")
			delete(item, "usage")
			continue
		}
		r, ok := memo[raw]
		if !ok {
			r.value, r.err = fetch(raw)
			memo[raw] = r
		}
		if r.err != nil {
			item.put("usage_error", "request_failed")
			continue
		}
		usageHeader(item, r.value)
	}
	if len(s.items) == 0 {
		return nil
	}
	return s.save()
}
func (a *app) prepareProfile(s *subscriptions, item record, file string, raw []byte, settings ...options) error {
	profile, err := document(raw)
	if err != nil {
		return err
	}
	rev, err := token()
	if err != nil {
		return err
	}
	root := filepath.Join(filepath.Dir(s.index), "cache", rev)
	if err = os.MkdirAll(filepath.Dir(root), 0700); err != nil {
		return err
	}
	if err = os.Mkdir(root, 0700); err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(root)
		}
	}()
	online := item.text("kind") == "subscription"
	total, err := materialize(profile, filepath.Dir(file), root, online, settings...)
	if err != nil {
		return err
	}
	kind := "file"
	if online {
		kind = "subscription"
	}
	cache := ""
	if online && identifier.MatchString(item.text("revision")) {
		cache = s.cache(item)
	}
	if err = a.copyGeoWithCache(profile, root, filepath.Dir(file), online, cache, settings...); err != nil {
		return err
	}
	if err = writeSource(root, profile, raw, file, kind); err != nil {
		return err
	}
	secret, err := token()
	if err != nil {
		return err
	}
	// Preserve the source mode on disk, but derive a usable runtime for direct-mode subscriptions.
	if profile["mode"] == "direct" {
		profile["mode"] = "rule"
	}
	config, err := independent(profile, 17897, "127.0.0.1:19090", secret)
	if err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(root, "config.json"), config); err != nil {
		return err
	}
	body, e := os.ReadFile(filepath.Join(root, "config.json"))
	if e != nil {
		return e
	}
	core := filepath.Join(filepath.Dir(a.data), "mihomo")
	if len(settings) > 0 && settings[0]["core"] != "" {
		core = a.expand(settings[0]["core"])
	}
	if online && core == filepath.Join(filepath.Dir(a.data), "mihomo") {
		if _, statErr := os.Lstat(core); os.IsNotExist(statErr) {
			if e = a.restoreMissingCore(core, root, body); e != nil {
				return e
			}
		}
	}
	if e = validateWithCore(core, root, body); e != nil {
		return e
	}
	meta, e := verifySource(filepath.Join(root, "source"))
	if e != nil {
		return e
	}
	// Keep verified databases available even for inactive subscriptions.
	if online {
		for _, name := range geoNames {
			src, e := localFile(root, name)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return e
			}
			if _, e = localFile(a.data, name); os.IsNotExist(e) {
				if e = copyFile(src, filepath.Join(a.data, name), 0600); e != nil {
					return e
				}
			} else if e != nil {
				return e
			}
		}
	}
	item.put("source_identity", meta.text("identity"))
	item.put("source_digest", meta.text("snapshot_digest"))
	item.put("revision", rev)
	item.put("updated_at", time.Now().UTC().Format(time.RFC3339))
	item["node_count"], _ = json.Marshal(total)
	item["group_count"], _ = json.Marshal(len(sequence(profile["proxy-groups"])))
	keep = true
	return nil
}

func collectFiles(from, to string, files changes) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected resource type")
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.Join(to, rel)] = data
		return nil
	})
}
func (a *app) applyProfile(s *subscriptions, item record) error {
	if !identifier.MatchString(item.text("revision")) {
		return errors.New("missing profile cache")
	}
	root := s.cache(item)
	if err := noLinks(root, filepath.Join(root, "config.json")); err != nil {
		return err
	}
	if _, e := verifySource(filepath.Join(root, "source")); e != nil {
		return e
	}
	data, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		return err
	}
	config, err := document(data)
	if err != nil {
		return err
	}
	path := filepath.Join(a.data, "config.json")
	var current record
	if err = read(path, &current); err != nil {
		return err
	}
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	var live record
	if err = c.request("GET", "/configs", nil, &live); err != nil {
		return err
	}
	if err = applyTun(config, tunPolicy{}, nil); err != nil {
		return err
	}
	for _, k := range []string{"mixed-port", "external-controller", "secret", "tun"} {
		if v := current[k]; v != nil {
			config[k] = v
		} else {
			delete(config, k)
		}
	}
	policy, e := readTunPolicy(filepath.Join(filepath.Dir(a.data), "tun-policy.json"))
	if e != nil {
		return e
	}
	if policy.Enabled {
		if err = applyTun(config, policy, upstreamDNS()); err != nil {
			return err
		}
	}
	for _, k := range []string{"log-level", "mode"} {
		if live[k] != nil {
			config[k] = live[k]
		}
	}
	previous, err := c.selections()
	if err != nil {
		return err
	}
	for _, candidate := range s.items {
		if candidate.text("id") == s.active {
			candidate["selections"], _ = json.Marshal(previous)
		}
	}
	selected := map[string]string{}
	if item["selections"] != nil {
		if err = json.Unmarshal(item["selections"], &selected); err != nil {
			return err
		}
	}
	if selected == nil {
		selected = map[string]string{}
	}
	if selected["GLOBAL"] == "" && previous["GLOBAL"] != "" {
		selected["GLOBAL"] = previous["GLOBAL"]
	}
	files := changes{}
	resources := filepath.Join(a.data, "subscription-resources", item.text("revision"))
	if err = noLinks(filepath.Dir(resources), resources); err != nil {
		return err
	}
	if err = collectFiles(root, resources, files); err != nil {
		return err
	}
	for path, body := range files {
		if strings.HasPrefix(path, filepath.Join(resources, "certs")+"/") {
			files[filepath.Join(a.data, "certs", filepath.Base(path))] = body
		}
	}
	for _, kind := range []string{"proxy-providers", "rule-providers"} {
		for _, provider := range mapping(config[kind]) {
			p := mapping(provider)
			name := str(p["path"])
			if name == "" {
				continue
			}
			if _, err = localFile(root, name); err != nil {
				return err
			}
			p["path"] = filepath.Join(resources, name)
		}
	}
	// A profile snapshot may contain older databases than the shared runtime.
	for _, name := range geoNames {
		if b, ok := files[filepath.Join(resources, name)]; ok {
			if _, e := localFile(a.data, name); os.IsNotExist(e) {
				files[filepath.Join(a.data, name)] = b
			} else if e != nil {
				return e
			}
		}
	}
	source := filepath.Join(a.data, "source")
	if err = noLinks(source); err != nil {
		return err
	}
	if _, err = os.Stat(source); err == nil {
		old := changes{}
		if err = collectFiles(source, source, old); err != nil {
			return err
		}
		for path := range old {
			files[path] = nil
		}
	}
	if _, err = os.Stat(filepath.Join(root, "source")); err == nil {
		if err = collectFiles(filepath.Join(root, "source"), source, files); err != nil {
			return err
		}
	}
	base := []string{}
	for _, line := range sequence(config["rules"]) {
		rule, ok := line.(string)
		if !ok {
			return errors.New("invalid base rule")
		}
		base = append(base, rule)
	}
	custom, err := a.customRules()
	if err != nil {
		return err
	}
	config["rules"] = combineRules(custom, base)
	if err = files.put(filepath.Join(a.data, "rules-base.json"), base); err != nil {
		return err
	}
	if err = files.put(filepath.Join(a.data, "subscription.json"), object{"id": item.text("id")}); err != nil {
		return err
	}
	if err = files.put(path, config); err != nil {
		return err
	}
	files[s.index], err = s.encode()
	if err != nil {
		return err
	}
	_, err = a.commitConfig("subscription", c, files, previous, selected)
	return err
}
func (a *app) refresh(s *subscriptions, item record, activate bool) error {
	raw := s.subscriptionURL(item)
	if !validURL(raw) {
		return errors.New(a.tr("Snapshot has no subscription URL", "快照没有订阅地址"))
	}
	data, headers, err := download(raw)
	if err != nil {
		return err
	}
	if item.text("kind") == "snapshot" {
		item.put("kind", "subscription")
		item.put("url", raw)
		delete(item, "source_identity")
		delete(item, "source_digest")
	}
	usageHeader(item, headers.Get("Subscription-Userinfo"))
	if err = a.prepareProfile(s, item, raw, data); err != nil {
		return err
	}
	if activate {
		err = a.applyProfile(s, item)
	} else {
		err = s.save()
	}
	if err != nil {
		// A failed reload may have left a recovery journal. Only discard an
		// unreferenced candidate after confirming the index on disk.
		if disk, e := a.subscriptions(); e == nil {
			referenced := false
			for _, v := range disk.items {
				if v.text("revision") == item.text("revision") {
					referenced = true
				}
			}
			if !referenced {
				os.RemoveAll(s.cache(item))
			}
		}
	}
	return err
}
func (a *app) subscriptionCommand(command string, args []string) error {
	machine := false
	var values []string
	for _, v := range args {
		if v == "--json" {
			machine = true
			continue
		}
		if strings.HasPrefix(v, "-") {
			return errUsage
		}
		values = append(values, v)
	}
	if len(values) != 1 {
		return errUsage
	}
	name := values[0]
	return a.locked(func() error {
		s, err := a.subscriptions()
		if err != nil {
			return err
		}
		if command == "refresh" {
			if err = s.refreshUsage(func(raw string) (string, error) {
				_, headers, e := download(raw)
				return headers.Get("Subscription-Userinfo"), e
			}); err != nil {
				return err
			}
			return a.list(machine)
		}
		if command == "update" && name == "all" {
			failed := 0
			results := []object{}
			for _, old := range s.items {
				item := s.find(old.text("name"))
				if item == nil || item.text("url") == "" {
					continue
				}
				if err = a.refresh(s, item, item.text("id") == s.active); err != nil {
					results = append(results, object{"id": item.text("id"), "name": item.text("name"), "ok": false, "effect": "unknown"})
					failed++
					s, err = a.subscriptions()
					if err != nil {
						return err
					}
				}
			}
			if a.machine && command == "update" {
				for _, item := range s.items {
					if item.text("url") == "" {
						continue
					}
					found := false
					for _, row := range results {
						if row["id"] == item.text("id") {
							found = true
							break
						}
					}
					if !found {
						results = append(results, object{"id": item.text("id"), "name": item.text("name"), "ok": true, "effect": "applied"})
					}
				}
				return output(object{"results": results})
			}
			if failed > 0 {
				return fmt.Errorf("%d profile updates failed", failed)
			}
		} else {
			item := s.find(name)
			if item == nil {
				return errors.New(a.tr("Unknown profile", "未找到配置"))
			}
			if command == "switch" && item.text("revision") != "" {
				err = a.applyProfile(s, item)
			} else {
				err = a.refresh(s, item, command == "switch" || item.text("id") == s.active)
			}
			if err != nil {
				return err
			}
		}
		if machine {
			return a.list(machine)
		}
		fmt.Println("✓", strings.TrimSuffix(command, "-one"), clean(name))
		return nil
	})
}
