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
func usageHeader(item record, value string) {
	usage := map[string]uint64{}
	for _, pair := range strings.Split(value, ";") {
		key, text, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(text, 10, 64)
		if err == nil {
			usage[key] = n
		}
	}
	item.put("usage_checked_at", time.Now().UTC().Format(time.RFC3339))
	delete(item, "usage_error")
	for _, key := range []string{"upload", "download", "total"} {
		if _, ok := usage[key]; !ok {
			delete(item, "usage")
			return
		}
	}
	item["usage"], _ = json.Marshal(usage)
}
func (a *app) prepareProfile(s *subscriptions, item record, file string, raw []byte) error {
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
	total, err := materialize(profile, filepath.Dir(file), root, online)
	if err != nil {
		return err
	}
	kind := "file"
	if online {
		kind = "subscription"
	}
	if err = writeSource(root, profile, raw, file, kind); err != nil {
		return err
	}
	secret, err := token()
	if err != nil {
		return err
	}
	config, err := independent(profile, 17897, "127.0.0.1:19090", secret)
	if err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(root, "config.json"), config); err != nil {
		return err
	}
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
	for _, k := range []string{"mixed-port", "external-controller", "secret", "tun"} {
		if v := current[k]; v != nil {
			config[k] = v
		} else {
			delete(config, k)
		}
	}
	var policy tunPolicy
	if e := read(filepath.Join(filepath.Dir(a.data), "tun-policy.json"), &policy); e == nil {
		if policy.Enabled {
			if err = applyTun(config, policy, upstreamDNS()); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(e) {
		return e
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
	for _, name := range []string{"Country.mmdb", "geoip.metadb", "geoip.dat", "geosite.dat", "ASN.mmdb"} {
		if b, ok := files[filepath.Join(resources, name)]; ok {
			files[filepath.Join(a.data, name)] = b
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
func (a *app) refresh(s *subscriptions, item record, activate, usageOnly bool) error {
	raw := item.text("url")
	data, headers, err := download(raw)
	if err != nil {
		if usageOnly {
			item.put("usage_error", "request_failed")
			if e := s.save(); e != nil {
				return e
			}
		}
		return err
	}
	usageHeader(item, headers.Get("Subscription-Userinfo"))
	if usageOnly {
		return s.save()
	}
	if err = a.prepareProfile(s, item, raw, data); err != nil {
		return err
	}
	if activate {
		return a.applyProfile(s, item)
	}
	return s.save()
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
		if command == "refresh" || command == "update" && name == "all" {
			failed := 0
			results := []object{}
			for _, old := range s.items {
				item := s.find(old.text("name"))
				if item == nil || item.text("url") == "" {
					continue
				}
				if err = a.refresh(s, item, item.text("id") == s.active, command == "refresh"); err != nil {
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
				err = a.refresh(s, item, command == "switch" || item.text("id") == s.active, false)
			}
			if err != nil {
				return err
			}
		}
		if machine || command == "refresh" {
			return a.list(machine)
		}
		fmt.Println("✓", command, clean(name))
		return nil
	})
}
