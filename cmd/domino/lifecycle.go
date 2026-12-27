// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (a *app) registerInstalled(opts options) error {
	file := filepath.Join(a.data, "config.json")
	var manifest record
	manifestPath := filepath.Join(filepath.Dir(a.data), "manifest.json")
	if err := read(manifestPath, &manifest); err != nil {
		return err
	}
	if string(manifest["awaiting_subscription"]) == "true" {
		return nil
	}
	s, err := a.subscriptions()
	if err != nil {
		return err
	}
	rawURL := manifest.text("subscription")

	name := manifest.text("name")
	if name == "" {
		name = opts["name"]
	}
	if rawURL != "" {
		if !validURL(rawURL) {
			return errors.New("invalid subscription URL")
		}
		if name == "" {
			u, _ := url.Parse(rawURL)
			name = u.Hostname()
		}
	} else if name == "" {
		name = "Domino"
	}
	if !validName(name) {
		return errors.New("invalid profile name")
	}
	meta, e := verifySource(filepath.Join(a.data, "source"))
	if e != nil {
		return e
	}
	var item record
	for _, existing := range s.items {
		if rawURL != "" && existing.text("url") == rawURL || rawURL == "" && meta != nil && existing.text("kind") == "snapshot" && existing.text("source_identity") == meta.text("identity") {
			item = existing
			break
		}
	}
	if item == nil {
		if rawURL == "" && manifest.text("name") == "" && meta.text("profile_name") != "" {
			name = meta.text("profile_name")
		}
		name, e = s.uniqueName(name)
		if e != nil {
			return e
		}
		id, e := token()
		if e != nil {
			return e
		}
		item = record{}
		item.put("id", id)
		item.put("name", name)
		s.items = append(s.items, item)
	}
	if meta != nil {
		item.put("source_digest", meta.text("snapshot_digest"))
		item.put("source_identity", meta.text("identity"))
	}
	item.put("updated_at", time.Now().UTC().Format(time.RFC3339))
	item.put("kind", "snapshot")
	if rawURL != "" {
		item.put("url", rawURL)
		item.put("kind", "subscription")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	rev, err := token()
	if err != nil {
		return err
	}
	item.put("revision", rev)
	profile, err := document(b)
	if err != nil {
		return err
	}
	item["node_count"], _ = json.Marshal(len(sequence(profile["proxies"])))
	item["group_count"], _ = json.Marshal(len(sequence(profile["proxy-groups"])))
	files := changes{}
	if err = collectFiles(a.data, s.cache(item), files); err != nil {
		return err
	}
	delete(files, filepath.Join(s.cache(item), "cache.db"))
	var baseline []string
	if err = read(filepath.Join(a.data, "rules-base.json"), &baseline); err != nil {
		return err
	}
	profile["rules"] = baseline
	if err = files.put(filepath.Join(s.cache(item), "config.json"), profile); err != nil {
		return err
	}
	if err = files.write(); err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(a.data, "subscription.json"), object{"id": item.text("id")}); err != nil {
		return err
	}
	delete(manifest, "subscription")
	if err = saveJSON(manifestPath, manifest); err != nil {
		return err
	}
	return s.save()
}
func (a *app) uninstall(args []string) error {
	opts, pos, err := arguments(args, "yes batch dry-run", "")
	if err != nil || len(pos) != 0 {
		return errUsage
	}
	root := filepath.Dir(a.data)
	s := a.service()
	dirs := []string{root, a.prefs, a.backups(), filepath.Join(a.home, ".cache/domino"), filepath.Join(a.home, ".local/state/domino")}
	if runtime.GOOS == "darwin" {
		dirs = append(dirs, filepath.Join(a.home, "Library/Logs/domino"))
	}
	for _, path := range dirs {
		if err = noLinks(path, filepath.Dir(path)); err != nil {
			return err
		}
	}
	if err = s.owned(); err != nil {
		return err
	}
	if opts["dry-run"] != "" {
		for _, dir := range dirs {
			fmt.Println(dir)
		}
		fmt.Println(s.path)
		return nil
	}
	if err = confirm(a.tr("Remove Domino, profiles and backups?", "删除 Domino、配置及全部备份？"), opts); err != nil {
		return err
	}
	tun, e := readTunPolicy(filepath.Join(root, "tun-policy.json"))
	if e != nil {
		return e
	}
	if tun.Enabled {
		return errors.New("turn off TUN before removing Domino")
	}
	batch := opts["batch"] != ""
	return a.locked(func() error {
		files, err := a.integration(true)
		if err != nil {
			return err
		}
		if err = a.desktop("off", "", false, batch, false); err != nil {
			return err
		}
		if err = s.change("stop", batch); err != nil {
			return err
		}
		if runtime.GOOS == "darwin" {
			if s.privileged {
				return errors.New("turn off TUN before removing Domino")
			}
			if err = os.Remove(s.path); err != nil {
				return err
			}
			if _, err = os.Stat(filepath.Join(root, "Domino.app")); err == nil {
				exec.Command(registerTool, "-u", filepath.Join(root, "Domino.app")).Run()
			}
		} else {
			if err = systemCommand(true, batch, "systemctl", "disable", s.label); err != nil {
				return err
			}
			if err = systemCommand(true, batch, "rm", "-f", s.path); err != nil {
				return err
			}
			if err = systemCommand(true, batch, "systemctl", "daemon-reload"); err != nil {
				return err
			}
		}
		for path, body := range files {
			if err = writePreserve(path, body); err != nil {
				return err
			}
		}
		launcher := filepath.Join(a.home, ".local/bin/domino")
		if b, e := os.ReadFile(launcher); e == nil && strings.Contains(string(b), "# Managed by Domino CLI") {
			if err = os.Remove(launcher); err != nil {
				return err
			}
		}
		for _, dir := range dirs {
			if err = os.RemoveAll(dir); err != nil {
				return err
			}
		}
		fmt.Println(a.tr("Domino removed", "已卸载 Domino"))
		return nil
	})
}

func (a *app) snapshotCurrent(name string) error {
	if !validName(name) {
		return errUsage
	}
	return a.locked(func() error {
		s, err := a.subscriptions()
		if err != nil {
			return err
		}
		if s.find(name) != nil {
			return errors.New("profile name already exists")
		}
		id, err := token()
		if err != nil {
			return err
		}
		path := filepath.Join(a.data, "config.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		item := record{}
		item.put("id", id)
		item.put("name", name)
		item.put("kind", "snapshot")
		var base []string
		if e := read(filepath.Join(a.data, "rules-base.json"), &base); e == nil {
			var cfg record
			if err = json.Unmarshal(raw, &cfg); err != nil || cfg == nil {
				return errors.New("invalid runtime configuration")
			}
			cfg["rules"], _ = json.Marshal(base)
			raw, err = json.Marshal(cfg)
			if err != nil {
				return err
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		if err = a.prepareProfile(s, item, path, raw); err != nil {
			return err
		}
		s.items = append(s.items, item)
		return s.save()
	})
}
