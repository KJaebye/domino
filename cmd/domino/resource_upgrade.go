// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (a *app) upgradeResource(kind string) error {
	return a.withUpgradeLock(func() error {
		return a.locked(func() error {
			root := filepath.Dir(a.data)
			core := filepath.Join(root, "mihomo")
			if err := noLinks(root, a.data, core, filepath.Join(a.data, "config.json")); err != nil {
				return err
			}
			if err := checkArch(core, runtime.GOOS, runtime.GOARCH); err != nil {
				return err
			}
			policy, err := readTunPolicy(filepath.Join(root, "tun-policy.json"))
			if err != nil {
				return err
			}
			if runtime.GOOS == "darwin" && policy.Enabled {
				return errors.New(a.tr("Disable TUN before upgrading its protected runtime.", "请先关闭 TUN，再更新受保护的运行文件。"))
			}
			cfg, err := os.ReadFile(filepath.Join(a.data, "config.json"))
			if err != nil {
				return err
			}
			base, err := a.resourceBase()
			if err != nil {
				return err
			}
			if kind == "mihomo" {
				return a.upgradeCore(base, core, cfg)
			}
			return a.upgradeGeo(base, core, cfg)
		})
	})
}

func installedCoreVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, path, "-v").Output()
	if err != nil {
		return "", err
	}
	for _, word := range strings.Fields(string(b)) {
		if stableCoreTag.MatchString(word) {
			return word, nil
		}
	}
	return "", errors.New("cannot determine installed Mihomo stable version")
}

func (a *app) upgradeCore(base, core string, cfg []byte) error {
	current, err := installedCoreVersion(core)
	if err != nil {
		return err
	}
	u := coreUpdate{installed: current}
	raw, err := u.download(base, "latest", runtime.GOOS, runtime.GOARCH, "", downloadWithRoute)
	if err != nil {
		return err
	}
	if raw == nil {
		humanHeader("Mihomo", current+a.tr(" · No newer version", " · 已无更新版本"), "32")
		return nil
	}
	dir, err := os.MkdirTemp(filepath.Dir(core), ".mihomo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	candidate := filepath.Join(dir, "mihomo")
	if err = os.WriteFile(candidate, raw, 0700); err != nil {
		return err
	}
	if v, e := installedCoreVersion(candidate); e != nil || v != u.target {
		return errors.New("Mihomo binary version mismatch")
	}
	if err = validateWithCore(candidate, a.data, cfg); err != nil {
		return err
	}
	if err = os.Rename(candidate, core); err != nil {
		return err
	}
	humanHeader("Mihomo", current+" → "+u.target+a.tr(" · Takes effect on next start", " · 下次启动生效"), "32")
	return nil
}

func (a *app) upgradeGeo(base, core string, cfg []byte) error {
	profile, err := document(cfg)
	if err != nil {
		return err
	}
	wanted := geoRequirements(profile, a.data)
	for _, name := range geoNames {
		if _, e := localFile(a.data, name); e == nil {
			wanted[name] = true
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	if len(wanted) == 0 {
		humanHeader("Geo", a.tr("No installed or required databases", "没有已安装或需要的数据库"), "32")
		return nil
	}
	files, err := fetchGeo(base, "", a.data, wanted)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		humanHeader("Geo", a.tr("Already up to date", "已是最新版本"), "32")
		return nil
	}
	if err = a.replaceGeo(core, cfg, files); err != nil {
		return err
	}
	var updated []string
	for _, path := range names(files) {
		updated = append(updated, filepath.Base(path))
	}
	humanHeader("Geo", strings.Join(updated, ", ")+a.tr(" · Takes effect on next start", " · 下次启动生效"), "32")
	return nil
}

// Stage the whole set first. Validate against a separate data directory so
// the running machine never observes an unverified download.
func (a *app) replaceGeo(core string, cfg []byte, files changes) error {
	stage, err := os.MkdirTemp(filepath.Dir(a.data), ".geo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	before := changes{}
	for _, name := range geoNames {
		path := filepath.Join(a.data, name)
		dst := filepath.Join(stage, name)
		if data, ok := files[path]; ok {
			old, e := os.ReadFile(path)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			before[path] = old
			if err = save(dst, data); err != nil {
				return err
			}
		} else if _, e := localFile(a.data, name); e == nil {
			if err = copyFile(path, dst, 0600); err != nil {
				return err
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	// Resolve only the active provider files. Historical subscription caches
	// can hold many copies of the same large databases.
	profile, err := document(cfg)
	if err != nil {
		return err
	}
	for _, key := range []string{"proxy-providers", "rule-providers"} {
		for _, value := range mapping(profile[key]) {
			provider := mapping(value)
			file := str(provider["path"])
			if file == "" {
				continue
			}
			path, e := localFile(a.data, file)
			if e != nil {
				return e
			}
			rel := filepath.Join("providers", digest([]byte(path))[:24])
			if e = copyFile(path, filepath.Join(stage, rel), 0600); e != nil {
				return e
			}
			provider["path"] = rel
		}
	}
	certs := filepath.Join(a.data, "certs")
	if _, e := os.Lstat(certs); !os.IsNotExist(e) {
		if err = cloneRuntime(certs, filepath.Join(stage, "certs")); err != nil {
			return err
		}
	}
	candidate, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	if err = validateWithCore(core, stage, candidate); err != nil {
		return err
	}
	for _, path := range names(files) {
		if err = os.Rename(filepath.Join(stage, filepath.Base(path)), path); err != nil {
			if e := before.write(); e != nil {
				return fmt.Errorf("Geo recovery incomplete: %w", e)
			}
			return err
		}
	}
	return nil
}

// Repair an installed runtime only. A subscription must never replace a
// running user's existing core or turn a profile import into an installation.
func (a *app) restoreMissingCore(core, root string, cfg []byte) error {
	active, err := os.ReadFile(filepath.Join(a.data, "config.json"))
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(core), ".repair-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	candidate := filepath.Join(dir, "mihomo")
	if err = a.obtainCore(options{"mihomo-version": "latest"}, candidate, runtime.GOOS, runtime.GOARCH); err != nil {
		return err
	}
	if err = validateWithCore(candidate, root, cfg); err != nil {
		return err
	}
	if err = validateWithCore(candidate, a.data, active); err != nil {
		return err
	}
	return os.Link(candidate, core)
}
