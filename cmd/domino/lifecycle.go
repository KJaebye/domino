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
	"strings"
	"syscall"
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
		x, y := a[i], b[i]
		if len(x) != len(y) {
			return len(x) > len(y)
		}
		if x != y {
			return x > y
		}
	}
	return strings.Contains(current, "-")
}
func (a *app) autoUpgrade() (bool, error) {
	path := filepath.Join(a.prefs, "upgrade.json")
	if err := noLinks(filepath.Dir(a.prefs), a.prefs, path); err != nil {
		return false, err
	}
	var cfg record
	if e := read(path, &cfg); os.IsNotExist(e) {
		return false, nil
	} else if e != nil {
		return false, e
	}
	flag := string(cfg["auto"])
	if len(cfg) != 2 || string(cfg["version"]) != "1" || flag != "true" && flag != "false" {
		return false, errors.New("invalid automatic upgrade settings")
	}
	return flag == "true", nil
}
func (a *app) upgrade(args []string) error {
	if len(args) > 0 && args[0] == "auto" {
		path := filepath.Join(a.prefs, "upgrade.json")
		auto, err := a.autoUpgrade()
		if err != nil {
			return err
		}
		if len(args) > 2 {
			return errUsage
		}
		if len(args) == 2 && args[1] != "status" {
			if args[1] != "on" && args[1] != "off" {
				return errUsage
			}
			auto = args[1] == "on"
			if err := saveJSON(path, object{"version": 1, "auto": auto}); err != nil {
				return err
			}
		}
		fmt.Println(a.tr("Automatic upgrades", "自动升级"), auto)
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
		Prerelease *bool
		Draft      *bool
	}
	if json.Unmarshal(data, &release) != nil || release.Prerelease == nil || release.Draft == nil || *release.Prerelease || *release.Draft || !stableVersion.MatchString(release.Tag) {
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
	return a.withUpgradeLock(func() error {
		return upgradePackage(path, release.Tag, quiet, query, func(privileged bool, program string, args ...string) error {
			if privileged && os.Geteuid() != 0 {
				args = append([]string{"-n", program}, args...)
				program = "sudo"
			}
			if err := exec.Command(program, args...).Run(); err != nil {
				return errors.New("package upgrade failed")
			}
			return nil
		})
	})
}

func (a *app) withUpgradeLock(run func() error) error {
	dir := filepath.Join(a.home, ".local/state/domino")
	path := filepath.Join(dir, "upgrade.lock")
	if e := noLinks(filepath.Join(a.home, ".local"), filepath.Dir(dir), dir, path); e != nil {
		return e
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another upgrade is running")
	}
	return run()
}

func upgradePackage(path, tag string, automatic bool, inspect func(string, ...string) (string, bool), run func(bool, string, ...string) error) error {
	if !stableVersion.MatchString(tag) {
		return errors.New("invalid version")
	}
	launcher := ""
	switch {
	case strings.HasPrefix(path, "/opt/homebrew/Cellar/domino/"):
		launcher = "/opt/homebrew/bin/domino"
	case strings.HasPrefix(path, "/usr/local/Cellar/domino/"):
		launcher = "/usr/local/bin/domino"
	case path == "/usr/bin/domino" || strings.HasPrefix(path, "/usr/lib/domino/cli/"):
		owner, ok := inspect("dpkg-query", "-S", path)
		if !ok || !strings.HasPrefix(owner, "domino-proxy: ") {
			return errors.New("unverified package ownership")
		}
		launcher = "/usr/bin/domino"
	default:
		return errors.New("update this build from its source checkout or signed package")
	}
	installed := func() (bool, error) {
		actual, ok := inspect(launcher, "--version")
		actual = strings.TrimSpace(actual)
		if !ok || !stableVersion.MatchString(actual) {
			return false, errors.New("upgrade could not be verified")
		}
		return !newer(tag, actual), nil
	}
	if done, e := installed(); e != nil || done {
		return e
	}
	if launcher == "/usr/bin/domino" {
		if !automatic && os.Geteuid() != 0 {
			if e := run(false, "sudo", "-v"); e != nil {
				return e
			}
		}
		if e := run(true, "apt-get", "update"); e != nil {
			return e
		}
		if e := run(true, "apt-get", "install", "--yes", "--only-upgrade", "domino-proxy="+strings.TrimPrefix(tag, "v")); e != nil {
			return e
		}
	} else if e := run(false, "brew", "upgrade", "KJaebye/tap/domino"); e != nil {
		return e
	}
	if done, e := installed(); e != nil || !done {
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
