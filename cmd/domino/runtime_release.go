// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type stableRelease struct {
	Tag        string `json:"tag_name"`
	Prerelease *bool
	Draft      *bool
	Assets     []releaseAsset
}

type releaseAsset struct {
	Name, Digest string
	Size         int64
}

func (a *app) installRuntimeRelease(release stableRelease, fetch coreFetch) error {
	v := strings.TrimPrefix(release.Tag, "v")
	if !stableVersion.MatchString(v) || !newer(v, version) {
		return errors.New("invalid upgrade version")
	}
	name := "domino-runtime-" + v + ".tar.gz"
	const limit = 128 << 20
	expected, size := "", int64(0)
	for _, asset := range release.Assets {
		if asset.Name == name {
			if size != 0 || len(asset.Digest) != 71 || !strings.HasPrefix(asset.Digest, "sha256:") || asset.Size <= 0 || asset.Size > limit {
				return errors.New("invalid runtime asset metadata")
			}
			expected, size = asset.Digest, asset.Size
		}
	}
	if size == 0 {
		return errors.New("missing verified runtime archive")
	}
	url := "https://github.com/KJaebye/domino/releases/download/" + release.Tag + "/" + name
	data, _, err := fetch(url, downloadRoute{}, 5*time.Minute, limit)
	if err != nil {
		return errors.New("could not download Domino runtime")
	}
	if int64(len(data)) != size || "sha256:"+digest(data) != expected {
		return errors.New("runtime archive checksum mismatch")
	}
	path, err := runningCLI()
	if err != nil {
		return err
	}
	root := archiveRoot(path)
	base := filepath.Dir(a.data)
	if root != "" {
		base = root
	}
	work, err := os.MkdirTemp(base, ".release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if err = unpack(bytes.NewReader(data), work); err != nil {
		return err
	}
	host := runtime.GOOS + "-" + runtime.GOARCH
	exe := filepath.Join(work, "domino-"+v, "cli/domino-targets", "domino-"+host)
	set, err := readPlatformSet(exe, host)
	if err != nil || set == nil {
		return badPlatformSet
	}
	if err = os.Chmod(exe, 0700); err != nil {
		return err
	}
	if root != "" {
		for _, key := range cliPlatforms {
			if err = set.check(set.path(key), key); err != nil {
				return err
			}
		}
		return a.replaceArchive(root, filepath.Join(work, "domino-"+v), v)
	}
	return a.runRuntimeSync(exe, v)
}

// The verified candidate supplies its own completions and shell helper. The
// parent holds the upgrade lock; the child takes the runtime lock itself.
func (a *app) runRuntimeSync(exe, want string) error {
	actual, ok := runtimeVersion(exe)
	if !ok || strings.TrimSpace(actual) != want {
		return errors.New("unexpected CLI version")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--sync-runtime")
	cmd.Env = append(os.Environ(), "HOME="+a.home, "DOMINO_NO_UPDATE_CHECK=1")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("runtime migration failed: %w", err)
	}
	if actual, ok = runtimeVersion(a.runtimePath()); !ok || strings.TrimSpace(actual) != want {
		return errors.New("runtime upgrade could not be verified")
	}
	return nil
}

// First execution of a fresh native binary can take longer than a status probe.
func runtimeVersion(exe string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, exe, "--version").Output()
	return strings.TrimSpace(string(b)), err == nil
}
