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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func (a *app) capture(args []string) error {
	opts, pos, err := arguments(args, sourceFlags, sourceValues)
	if err != nil || len(pos) > 1 || len(pos) == 1 && (pos[0] != "all" || opts["source"] != "") {
		return errUsage
	}
	paths := a.sources()
	if opts["source"] != "" {
		paths = []string{a.expand(opts["source"])}
	}
	if len(paths) == 0 {
		return errors.New(a.tr("No local profiles found", "未发现本地配置"))
	}
	if len(pos) == 0 {
		selected, err := a.choose(a.tr("Profile", "配置"), paths, "")
		if err != nil {
			return err
		}
		paths = []string{selected}
	}
	if err = confirm(a.tr("Import profiles and start Domino?", "导入配置并启动 Domino？"), opts); err != nil {
		return err
	}
	_, statErr := os.Stat(filepath.Join(a.data, "config.json"))
	initial := os.IsNotExist(statErr)
	if initial {
		initArgs := []string{"--source", paths[0]}
		if meta, e := vergeProfile(paths[0]); e == nil {
			initArgs = append(initArgs, "--name", meta.name)
		}
		if opts["no-shell-env"] != "" {
			initArgs = append(initArgs, "--no-shell-env")
		}
		for _, key := range []string{"core", "proxy-port", "api-port", "test-url", "mihomo-version", "controller", "controller-socket", "local-proxy", "resource-dir"} {
			if opts[key] != "" {
				initArgs = append(initArgs, "--"+key, opts[key])
			}
		}
		if opts["batch"] != "" {
			initArgs = append(initArgs, "--batch")
		}
		if err = a.install(initArgs); err != nil {
			return err
		}
	}
	err = a.locked(func() error {
		s, err := a.subscriptions()
		if err != nil {
			return err
		}
		for i, file := range paths {
			if initial && i == 0 {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			hash := digest(data)
			duplicate := false
			for _, v := range s.items {
				if v.text("source_digest") == hash {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
			if name == "config" {
				name = filepath.Base(filepath.Dir(file))
			}
			meta, _ := vergeProfile(file)
			if meta.name != "" {
				name = meta.name
			}
			if !validName(name) {
				name = "Domino"
			}
			base := name
			for n := 2; s.find(name) != nil; n++ {
				name = fmt.Sprintf("%s %d", base, n)
			}
			id, err := token()
			if err != nil {
				return err
			}
			item := record{}
			item.put("name", name)
			item.put("id", id)
			item.put("kind", "snapshot")
			item.put("source_digest", hash)
			if err = a.prepareProfile(s, item, file, data); err != nil {
				return err
			}

			s.items = append(s.items, item)
			if err = s.save(); err != nil {
				return err
			}
			fmt.Println("✓", clean(name))
		}
		return nil
	})
	if err != nil {
		return err
	}
	var flags []string
	if opts["batch"] != "" {
		flags = []string{"--batch"}
	}
	return a.serviceCommand("start", flags)
}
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
	item := s.find(name)
	hash := manifest.text("source_digest")
	if hash != "" && rawURL == "" {
		for _, existing := range s.items {
			if existing.text("source_digest") == hash && existing.text("kind") == "snapshot" {
				item = existing
				break
			}
		}
	}
	if item != nil && (rawURL == "" && (hash == "" || item.text("source_digest") != hash) || item.text("url") != rawURL) {
		base := name
		for i := 2; s.find(name) != nil; i++ {
			name = fmt.Sprintf("%s %d", base, i)
		}
		item = nil
	}
	if item == nil {
		id, err := token()
		if err != nil {
			return err
		}
		item = record{}
		item.put("id", id)
		item.put("name", name)
		s.items = append(s.items, item)
	}
	if hash != "" {
		item.put("source_digest", hash)
	}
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
	var tun struct{ Enabled bool }
	if read(filepath.Join(root, "tun-policy.json"), &tun) == nil && tun.Enabled {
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

var stableVersion = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

func newer(candidate, current string) bool {
	a, b := stableVersion.FindStringSubmatch(candidate), stableVersion.FindStringSubmatch(strings.SplitN(current, "-", 2)[0])
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return strings.Contains(current, "-")
}
func (a *app) upgrade(args []string) error {
	if len(args) > 0 && args[0] == "auto" {
		path := filepath.Join(a.prefs, "upgrade.json")
		if err := noLinks(path, a.prefs); err != nil {
			return err
		}
		var policy struct {
			Version int
			Auto    bool
		}
		if err := read(path, &policy); err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(args) > 2 {
			return errUsage
		}
		if len(args) == 2 && args[1] != "status" {
			if args[1] != "on" && args[1] != "off" {
				return errUsage
			}
			policy.Auto = args[1] == "on"
			if err := saveJSON(path, object{"version": 1, "auto": policy.Auto}); err != nil {
				return err
			}
		}
		fmt.Println(a.tr("Automatic upgrades", "自动升级"), policy.Auto)
		return nil
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "check" {
		return errUsage
	}
	return a.checkUpgrade(len(args) == 0, false)
}
func (a *app) checkUpgrade(install, quiet bool) error {
	data, _, err := downloadVia("https://api.github.com/repos/KJaebye/domino/releases/latest", "", 4*time.Second)
	if err != nil {
		return err
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Prerelease bool
		Draft      bool
	}
	if json.Unmarshal(data, &release) != nil || release.Prerelease || release.Draft || !stableVersion.MatchString(release.Tag) {
		return errors.New("invalid stable release")
	}
	if !quiet || newer(release.Tag, version) {
		fmt.Println(version, "·", release.Tag)
	}
	if !install || !newer(release.Tag, version) {
		return nil
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	switch {
	case strings.Contains(path, "/Cellar/domino/"):
		err = systemCommand(false, false, "brew", "upgrade", "domino")
	case path == "/usr/bin/domino":
		err = systemCommand(true, false, "apt-get", "install", "--only-upgrade", "domino-proxy")
	default:
		return errors.New("update this build from its source checkout or signed package")
	}
	if err != nil {
		return err
	}
	if actual, ok := query("domino", "--version"); !ok || newer(release.Tag, strings.TrimSpace(actual)) {
		return errors.New("upgrade could not be verified")
	}
	return nil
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
		if err = a.prepareProfile(s, item, path, raw); err != nil {
			return err
		}
		s.items = append(s.items, item)
		return s.save()
	})
}
