// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var cliPlatforms = []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}
var badPlatformSet = errors.New("incomplete or inconsistent CLI targets; extract the complete Domino package again")

// Each public archive contains a runnable host CLI and the other three
// executables as data. A deployment rotates that same set to a new host.
// SHA256SUMS always names all four by platform, independent of which is live.
type platformSet struct {
	executable, host string
	sums             map[string]string
}

// Universal distributions keep all four executables in one directory.
// A staged runtime moves the host program out of that directory.
func targetDir(executable, host string) string {
	dir := filepath.Dir(executable)
	if filepath.Base(dir) == "domino-targets" && filepath.Base(executable) == "domino-"+host {
		return dir
	}
	return filepath.Join(dir, "domino-targets")
}

func readPlatformSet(executable, host string) (*platformSet, error) {
	dir := targetDir(executable, host)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.IsDir() {
		return nil, badPlatformSet
	}
	index := filepath.Join(dir, "SHA256SUMS")
	info, err = os.Lstat(index)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024 {
		return nil, badPlatformSet
	}
	raw, err := os.ReadFile(index)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || len(fields[0]) != 64 || !strings.HasPrefix(fields[1], "domino-") {
			return nil, badPlatformSet
		}
		if _, e := hex.DecodeString(fields[0]); e != nil {
			return nil, badPlatformSet
		}
		key := strings.TrimPrefix(fields[1], "domino-")
		if sums[key] != "" {
			return nil, badPlatformSet
		}
		sums[key] = fields[0]
	}
	if len(sums) != len(cliPlatforms) || sums[host] == "" {
		return nil, badPlatformSet
	}
	for _, key := range cliPlatforms {
		if sums[key] == "" {
			return nil, badPlatformSet
		}
	}
	set := &platformSet{executable, host, sums}
	if err = set.check(executable, host); err != nil {
		return nil, err
	}
	return set, nil
}

func (s *platformSet) path(key string) string {
	if key == s.host {
		return s.executable
	}
	return filepath.Join(targetDir(s.executable, s.host), "domino-"+key)
}
func (s *platformSet) check(path, key string) error {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > 128<<20 {
		return badPlatformSet
	}
	system, arch, _ := strings.Cut(key, "-")
	if e = checkArch(path, system, arch); e != nil {
		return badPlatformSet
	}
	b, e := buildinfo.ReadFile(path)
	if e != nil || b.Path != "github.com/KJaebye/domino/cmd/domino" {
		return badPlatformSet
	}
	sum, e := fileHash(path)
	if e != nil || sum != s.sums[key] {
		return fmt.Errorf("%w (%s)", badPlatformSet, key)
	}
	return nil
}
func (s *platformSet) copyTo(dst, host string, full bool) error {
	if s.sums[host] == "" {
		return errUsage
	}
	var index strings.Builder
	for _, key := range cliPlatforms {
		if !full && key != host {
			continue
		}
		path := s.path(key)
		if key != s.host {
			if e := s.check(path, key); e != nil {
				return e
			}
		}
		out, mode := dst, os.FileMode(0700)
		if key != host {
			out = filepath.Join(filepath.Dir(dst), "domino-targets", "domino-"+key)
			mode = 0600
		}
		if err := copyFile(path, out, mode); err != nil {
			return err
		}
		if sum, e := fileHash(out); e != nil || sum != s.sums[key] {
			return badPlatformSet
		}
		fmt.Fprintf(&index, "%s  domino-%s\n", s.sums[key], key)
	}
	if !full {
		return nil
	}
	return save(filepath.Join(filepath.Dir(dst), "domino-targets", "SHA256SUMS"), []byte(index.String()))
}

// On SSH bootstrap only cli/domino is initially extracted. In that case
// retain the payloads in the bundle only if they match the running build.
func stageCLIs(dir string) error {
	path, e := runningCLI()
	if e != nil {
		return e
	}
	return stagePlatformSet(path, dir, runtime.GOOS+"-"+runtime.GOARCH)
}
func stagePlatformSet(path, dir, key string) error {
	dst := filepath.Join(dir, "domino")
	set, e := readPlatformSet(path, key)
	if e != nil {
		return e
	}
	if set != nil {
		return set.copyTo(dst, key, true)
	}
	if e = copyFile(path, dst, 0700); e != nil {
		return e
	}
	set, e = readPlatformSet(dst, key)
	if e != nil || set == nil {
		return e
	}
	for _, platform := range cliPlatforms {
		if platform != key {
			if e = set.check(set.path(platform), platform); e != nil {
				return e
			}
		}
	}
	return nil
}

func runningCLI() (string, error) {
	path, e := os.Executable()
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(path)
}
