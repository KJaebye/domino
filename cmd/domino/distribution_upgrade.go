// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func nativeRoot(path string) string {
	suffix := "/cli/domino-targets/domino-" + runtime.GOOS + "-" + runtime.GOARCH
	if !strings.HasSuffix(path, suffix) {
		return ""
	}
	return strings.TrimSuffix(path, suffix)
}

func wheelPrefix(path string) string {
	root := nativeRoot(path)
	if !strings.HasSuffix(root, "/share/domino-proxy") {
		return ""
	}
	return strings.TrimSuffix(root, "/share/domino-proxy")
}

// pipx exposes the wheel's launcher through a symlink. Leave both the
// symlink and regular user-installed scripts under the installer's control.
func packageOwnsLauncher(source, launcher string) bool {
	owner := packageLauncher(source)
	if root := archiveRoot(source); root != "" {
		owner = filepath.Join(root, "bin/domino")
	}
	if owner == "" {
		return false
	}
	resolved, err := filepath.EvalSymlinks(launcher)
	return err == nil && resolved == owner
}

// Ask the original interpreter to prove that its installed distribution
// actually lists this executable. Never install into an unrelated environment.
func upgradeWheel(path, tag string, inspect func(string, ...string) (string, bool), run func(bool, string, ...string) error) error {
	prefix := wheelPrefix(path)
	python := filepath.Join(prefix, "bin/python")
	flags := []string{"-I", "-m", "pip", "--disable-pip-version-check", "--no-input"}
	user := false
	if _, err := os.Stat(filepath.Join(prefix, "pyvenv.cfg")); os.IsNotExist(err) {
		python = "python3"
		flags[0] = "-E"
		base, ok := inspect(python, "-E", "-m", "site", "--user-base")
		user = ok && strings.TrimSpace(base) == prefix
	} else if err != nil {
		return err
	}
	info, ok := inspect(python, append(flags, "show", "-f", "domino-proxy")...)
	location := ""
	owned := false
	for _, line := range strings.Split(info, "\n") {
		if strings.HasPrefix(line, "Location: ") {
			location = strings.TrimSpace(strings.TrimPrefix(line, "Location: "))
		}
		if filepath.IsAbs(location) && strings.HasPrefix(line, "  ") && filepath.Join(location, strings.TrimSpace(line)) == path {
			owned = true
		}
	}
	if !ok || !owned {
		return errors.New("could not verify domino-proxy in the original pip environment")
	}
	args := append(flags, "install", "--upgrade", "--only-binary=:all:", "--no-deps", "domino-proxy=="+strings.TrimPrefix(tag, "v"))
	if user {
		args = append(args, "--user")
	}
	return run(false, python, args...)
}

// Identify the extracted GitHub runtime, excluding package-manager layouts.
func archiveRoot(path string) string {
	root := nativeRoot(path)
	if root == "" || packageLauncher(path) != "" {
		return ""
	}
	for _, name := range []string{"bin/domino", "bin/domino-install", "cli/domino-targets/SHA256SUMS", "LICENSE", "NOTICE"} {
		info, e := os.Lstat(filepath.Join(root, name))
		if e != nil || !info.Mode().IsRegular() {
			return ""
		}
	}
	return root
}

func (a *app) replaceArchive(root, download, want string) error {
	targets := filepath.Join(root, "cli/domino-targets")
	if err := noLinks(filepath.Join(root, "cli"), filepath.Join(root, "bin"), targets); err != nil {
		return err
	}
	entries, err := os.ReadDir(targets)
	if err != nil {
		return err
	}
	allowed := map[string]bool{"SHA256SUMS": true}
	for _, key := range cliPlatforms {
		allowed["domino-"+key] = true
	}
	for _, item := range entries {
		if !allowed[item.Name()] || !item.Type().IsRegular() {
			return errors.New("unexpected files in CLI targets; refusing replacement")
		}
	}
	incoming := filepath.Join(download, "cli/domino-targets")
	for _, key := range cliPlatforms {
		if err = os.Chmod(filepath.Join(incoming, "domino-"+key), 0700); err != nil {
			return err
		}
	}
	files := changes{}
	for _, name := range []string{"bin/domino", "bin/domino-install", "cli/completion.bash", "cli/completion.zsh"} {
		b, e := os.ReadFile(filepath.Join(download, name))
		if e != nil {
			return e
		}
		files[filepath.Join(root, name)] = b
	}
	launcher := filepath.Join(root, "bin/domino")
	return replaceCLI(targets, incoming, files, func() error {
		if v, ok := runtimeVersion(launcher); !ok || v != want {
			return errors.New("archive upgrade could not be verified")
		}
		return a.syncIfInstalled(launcher, want)
	})
}

func (a *app) syncIfInstalled(launcher, want string) error {
	if _, err := os.Stat(filepath.Join(filepath.Dir(a.data), "manifest.json")); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return a.runRuntimeSync(launcher, want)
}
