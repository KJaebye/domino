// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const managedLauncher = "#!/bin/sh\n# Managed by Domino CLI\nexec \"$HOME/.local/share/domino/cli/domino\" \"$@\"\n"

func (a *app) runtimePath() string { return filepath.Join(filepath.Dir(a.data), "cli", "domino") }

func (a *app) runningRuntime(path string) bool {
	home, err := filepath.EvalSymlinks(a.home)
	return err == nil && path == filepath.Join(home, ".local/share/domino/cli/domino")
}

// Both SSH bootstrap and package upgrades use the new executable's embedded
// helpers. Never run the legacy Python code or touch the live controller.
func (a *app) syncRuntime(source string) (bool, error) {
	root := filepath.Dir(a.data)
	manifest := filepath.Join(root, "manifest.json")
	if _, err := os.Lstat(manifest); os.IsNotExist(err) {
		return false, nil
	}
	if root != filepath.Join(a.home, ".local/share/domino") {
		return false, errors.New("unexpected runtime location")
	}
	if err := noLinks(filepath.Join(a.home, ".local"), filepath.Dir(root), root, a.prefs, filepath.Dir(a.prefs)); err != nil {
		return false, err
	}
	changed := false
	err := a.locked(func() error {
		cli := filepath.Dir(a.runtimePath())
		launcher := filepath.Join(a.home, ".local/bin/domino")
		loader := filepath.Join(a.prefs, "proxy.env")
		legacy := filepath.Join(cli, "domino_cli.py")
		if err := noLinks(manifest, cli, a.runtimePath(), legacy, filepath.Dir(launcher), loader); err != nil {
			return err
		}
		var meta record
		if err := read(manifest, &meta); err != nil {
			return err
		}
		old := meta.text("cli_version")
		if !stableVersion.MatchString(old) || newer(old, version) {
			return errors.New("unknown or newer runtime CLI; refusing replacement")
		}
		python := strings.HasPrefix(old, "1.")
		entry := a.runtimePath()
		if python {
			entry = legacy
		}
		if info, e := os.Stat(entry); e != nil || !info.Mode().IsRegular() {
			return errors.New("missing managed runtime CLI")
		}
		hash, err := fileHash(source)
		if err != nil {
			return err
		}
		if !python && old == version && meta.text("cli_sha256") == hash {
			if live, e := fileHash(entry); e == nil && live == hash {
				return nil
			}
		}
		if a.runningRuntime(source) {
			return errors.New("runtime fingerprint mismatch")
		}
		files := changes{}
		if !packageOwnsLauncher(source, launcher) {
			if err := noLinks(launcher); err != nil {
				return err
			}
			body, err := os.ReadFile(launcher)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if err == nil {
				if string(body) != managedLauncher && !(python && strings.HasPrefix(string(body), "#!/usr/bin/env python3\n# Managed by Domino CLI\n") && strings.Contains(string(body), "domino_cli")) {
					return errors.New("unmanaged local command; refusing replacement")
				}
				files[launcher] = []byte(managedLauncher)
				if packageLauncher(source) != "" {
					files[launcher] = nil
				}
			} else if packageLauncher(source) == "" && string(meta["package_managed_cli"]) != "true" {
				files[launcher] = []byte(managedLauncher)
			}
		}
		if b, e := os.ReadFile(loader); e == nil {
			if !strings.HasPrefix(string(b), "# Managed by Domino shell integration v1") {
				return errors.New("unmanaged proxy.env")
			}
			files[loader], err = assets.ReadFile("assets/proxy.env")
			if err != nil {
				return err
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		work, err := os.MkdirTemp(root, ".upgrade-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(work)
		next := filepath.Join(work, "cli")
		if err = stagePlatformSet(source, next, runtime.GOOS+"-"+runtime.GOARCH); err != nil {
			return err
		}
		if _, e := os.Stat(filepath.Join(cli, "domino-targets", "SHA256SUMS")); e == nil {
			if _, e = os.Stat(filepath.Join(next, "domino-targets", "SHA256SUMS")); e != nil {
				return badPlatformSet
			}
		}
		if err = stageCompletions(next); err != nil {
			return err
		}
		meta.put("cli_version", version)
		meta.put("cli_sha256", hash)
		meta.put("platform", runtime.GOOS)
		meta.put("arch", runtime.GOARCH)
		if err = files.put(manifest, meta); err != nil {
			return err
		}
		verify := func() error {
			if sum, e := fileHash(a.runtimePath()); e != nil || sum != hash {
				return errors.New("runtime checksum mismatch")
			}
			if actual, ok := runtimeVersion(a.runtimePath()); !ok || strings.TrimSpace(actual) != version {
				return errors.New("runtime version mismatch")
			}
			return nil
		}
		if err = replaceCLI(cli, next, files, verify); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// Keep the previous tree and exact file modes until the new CLI passes readback.
func replaceCLI(cli, next string, files changes, verify func() error) (failure error) {
	old, err := os.MkdirTemp(filepath.Dir(cli), ".previous-")
	if err != nil {
		return err
	}
	defer os.Remove(old)
	saved := filepath.Join(old, "cli")
	modes := map[string]os.FileMode{}
	before := changes{}
	paths := names(files)
	for _, p := range paths {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("unsafe runtime file")
		}
		modes[p] = info.Mode().Perm()
		before[p], err = os.ReadFile(p)
		if err != nil {
			return err
		}
	}
	if err = os.Rename(cli, saved); err != nil {
		return err
	}
	var written []string
	defer func() {
		if failure == nil {
			if e := os.RemoveAll(saved); e != nil {
				failure = fmt.Errorf("CLI updated but old files remain in %s", old)
			}
			return
		}
		failed := false
		for _, p := range written {
			if writePreserve(p, before[p]) != nil || before[p] != nil && os.Chmod(p, modes[p]) != nil {
				failed = true
			}
		}
		if _, e := os.Lstat(cli); e == nil && os.Rename(cli, next) != nil {
			failed = true
		}
		if os.Rename(saved, cli) != nil {
			failed = true
		}
		if failed {
			failure = fmt.Errorf("%w; rollback incomplete; inspect %s", failure, old)
		}
	}()
	if err = os.Rename(next, cli); err != nil {
		return err
	}
	for _, p := range paths {
		written = append(written, p)
		if err = writePreserve(p, files[p]); err != nil {
			return err
		}
		if filepath.Base(p) == "domino" && files[p] != nil {
			if err = os.Chmod(p, 0700); err != nil {
				return err
			}
		}
	}
	return verify()
}
