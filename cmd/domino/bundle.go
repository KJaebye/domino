// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"debug/macho"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func pack(root, dest string) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		out.Close()
		if !keep {
			os.Remove(dest)
		}
	}()
	gz, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("bundle contains a non-regular file")
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm() & 0700), Size: info.Size()}
		if err = tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err = tw.Close(); err != nil {
		return err
	}
	if err = gz.Close(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	keep = true
	return nil
}
func unpack(input io.Reader, root string) error {
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for count := 0; count < 20000; count++ {
		h, err := tr.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, io.LimitReader(gz, 1<<20))
			return err
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return errors.New("unsafe bundle path")
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > 512<<20 || total+h.Size > 2<<30 {
			return errors.New("invalid bundle entry")
		}
		total += h.Size
		path := filepath.Join(root, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if name == "mihomo" || name == "cli/domino" {
			mode = 0700
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.CopyN(file, tr, h.Size)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return errors.New("too many archive entries")
}
func copyFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err = save(dst, data); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}
func checkArch(path, system, arch string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return checkCoreArch(f, system, arch)
}
func checkCoreArch(reader io.ReaderAt, system, arch string) error {
	if system == "darwin" {
		m, err := macho.NewFile(reader)
		if err != nil {
			return err
		}
		defer m.Close()
		if arch == "arm64" && m.Cpu == macho.CpuArm64 || arch == "amd64" && m.Cpu == macho.CpuAmd64 {
			return nil
		}
	} else if system == "linux" {
		f, err := elf.NewFile(reader)
		if err != nil {
			return err
		}
		defer f.Close()
		if arch == "arm64" && f.Machine == elf.EM_AARCH64 || arch == "amd64" && f.Machine == elf.EM_X86_64 {
			return nil
		}
	}
	return fmt.Errorf("expected %s/%s executable", system, arch)
}
func cliBinary(dst, system, arch string, full bool) error {
	if system != "darwin" && system != "linux" || arch != "amd64" && arch != "arm64" {
		return errUsage
	}
	path, err := runningCLI()
	if err != nil {
		return err
	}
	set, err := readPlatformSet(path, runtime.GOOS+"-"+runtime.GOARCH)
	if err != nil {
		return err
	}
	if set != nil {
		return set.copyTo(dst, system+"-"+arch, full)
	}
	if system == runtime.GOOS && arch == runtime.GOARCH {
		return copyFile(path, dst, 0700)
	}
	sibling := filepath.Join(filepath.Dir(path), "domino-"+system+"-"+arch)
	if checkArch(sibling, system, arch) == nil {
		return copyFile(sibling, dst, 0700)
	}
	dir := filepath.Dir(filepath.Dir(path))
	if filepath.Base(filepath.Dir(path)) != "build" {
		return errors.New("matching target binary required")
	}
	if _, err = os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	cmd := exec.Command("go", "build", "-trimpath", "-o", dst, "./cmd/domino")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+system, "GOARCH="+arch)
	cmd.Stderr = os.Stderr
	if err = cmd.Run(); err != nil {
		return err
	}
	return checkArch(dst, system, arch)
}
func (a *app) obtainCore(opts options, dst, system, arch string) error {
	source := a.expand(opts["core"])
	if source == "" && opts["mihomo-version"] == "" {
		installed := filepath.Join(filepath.Dir(a.data), "mihomo")
		if checkArch(installed, system, arch) == nil {
			source = installed
		}
	}
	if source != "" {
		if err := checkArch(source, system, arch); err != nil {
			return err
		}
		return copyFile(source, dst, 0700)
	}
	base, err := a.resourceBase()
	if err != nil {
		return err
	}
	raw, err := fetchCore(base, opts["mihomo-version"], system, arch, opts["local-proxy"], downloadWithRoute)
	if err != nil {
		return err
	}
	if err = save(dst, raw); err != nil {
		return err
	}
	return os.Chmod(dst, 0700)
}

const coreMirror = "https://downloads.oetree.cc/"

var stableCoreTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

type coreFetch func(string, downloadRoute, time.Duration, int64) ([]byte, http.Header, error)

func fetchCore(base, tag, system, arch, proxy string, fetch coreFetch) ([]byte, error) {
	return (&coreUpdate{}).download(base, tag, system, arch, proxy, fetch)
}

type coreUpdate struct{ installed, target string }

func (u *coreUpdate) download(base, tag, system, arch, proxy string, fetch coreFetch) ([]byte, error) {
	if tag == "" {
		tag = "latest"
	}
	if tag != "latest" && !stableCoreTag.MatchString(tag) {
		return nil, errors.New("invalid core version")
	}
	mirror := base
	if mirror == "" {
		mirror = coreMirror
	}
	var mirrorErr error
	for _, route := range mirrorRoutes(mirror, proxy) {
		raw, err := u.coreFrom(mirror, tag, system, arch, route, fetch)
		if err == nil {
			return raw, nil
		}
		mirrorErr = err
	}
	// Explicit resource directories may be private. Never bypass them.
	if base != "" {
		return nil, mirrorErr
	}
	raw, err := u.coreFrom("", tag, system, arch, downloadRoute{proxy: proxy}, fetch)
	if err != nil {
		return nil, fmt.Errorf("Mihomo mirror: %v; GitHub: %w", mirrorErr, err)
	}
	return raw, nil
}

func (u *coreUpdate) coreFrom(base, tag, system, arch string, route downloadRoute, fetch coreFetch) ([]byte, error) {
	api := base + "mihomo/" + tag + ".json"
	timeout := 45 * time.Second
	if base == "" {
		api = "https://api.github.com/repos/MetaCubeX/mihomo/releases/"
		if tag == "latest" {
			api += "latest"
		} else {
			api += "tags/" + tag
		}
	} else if base == coreMirror {
		timeout = 8 * time.Second
	}
	body, _, err := fetch(api, route, timeout, 4<<20)
	if err != nil {
		return nil, err
	}
	var release struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Assets            []struct {
			Name, Digest string
			URL          string `json:"browser_download_url"`
		}
	}
	if json.Unmarshal(body, &release) != nil || release.Draft || release.Prerelease || !stableCoreTag.MatchString(release.Tag) || stableCoreTag.MatchString(tag) && tag != release.Tag {
		return nil, errors.New("invalid Mihomo release")
	}
	u.target = release.Tag
	if u.installed != "" && !newer(release.Tag, u.installed) {
		return nil, nil
	}
	suffix := arch
	if suffix == "amd64" {
		suffix += "-v1"
	}
	name := "mihomo-" + system + "-" + suffix + "-" + release.Tag + ".gz"
	for _, asset := range release.Assets {
		if asset.Name != name || !allowedCoreURL(asset.URL, base, release.Tag, name) {
			continue
		}
		if base == coreMirror && asset.URL != base+"mihomo/"+release.Tag+"/"+system+"-"+arch+".gz" {
			continue
		}
		compressed, _, err := fetch(asset.URL, route, 3*time.Minute, 128<<20)
		if err != nil {
			return nil, err
		}
		if "sha256:"+digest(compressed) != asset.Digest {
			return nil, errors.New("core digest mismatch")
		}
		gz, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		raw, err := io.ReadAll(io.LimitReader(gz, (256<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(raw) > 256<<20 {
			return nil, errors.New("oversized Mihomo binary")
		}
		if err = checkCoreArch(bytes.NewReader(raw), system, arch); err != nil {
			return nil, err
		}
		return raw, nil
	}
	return nil, errors.New("no matching core release")
}

const sourceFlags = "no-shell-env batch yes verbose vscode restart-vscode"
const sourceValues = "source subscription name core proxy-port api-port test-url local-proxy controller controller-socket resource-dir mihomo-version vscode-settings"

func (a *app) prepareBundle(root, system, arch string, opts options) error {
	return a.prepareFrozenBundle(root, system, arch, opts, nil)
}
func (a *app) prepareFrozenBundle(root, system, arch string, opts options, frozen *capturedSource) error {
	if system != "darwin" && system != "linux" || arch != "arm64" && arch != "amd64" {
		return errUsage
	}
	port, api := opts.number("proxy-port", 17897), opts.number("api-port", 19091)
	if port < 1024 || port > 65535 || api < 1024 || api > 65535 || port == api {
		return errors.New("invalid or conflicting ports")
	}
	if opts["source"] != "" && opts["subscription"] != "" {
		return errUsage
	}
	if opts["test-url"] != "" && !validURL(opts["test-url"]) {
		return errUsage
	}
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0700); err != nil {
		return err
	}
	secret, err := token()
	if err != nil {
		return err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", api)
	cfg := object{"mixed-port": port, "external-controller": addr, "secret": secret, "bind-address": "127.0.0.1", "allow-lan": false, "mode": "rule", "log-level": "warning", "rules": []string{"MATCH,DIRECT"}}
	origin, kind := a.expand(opts["source"]), "file"
	var raw []byte
	if opts["subscription"] != "" {
		origin, kind = opts["subscription"], "subscription"
		if opts["controller"] != "" || opts["controller-socket"] != "" {
			return errUsage
		}
		raw, _, err = downloadVia(origin, opts["local-proxy"], 45*time.Second)
	} else if frozen != nil {
		origin, raw = frozen.path, frozen.raw
	} else if origin != "" {
		raw, err = readProfile(origin)
	}
	if err != nil {
		return err
	}
	if origin != "" {
		profile, err := document(raw)
		if err != nil {
			return err
		}
		var picks map[string]string
		if frozen != nil {
			profile, picks = frozen.profile, frozen.picks
		} else if a.savedClient(origin) && opts["controller"] == "" && opts["controller-socket"] == "" {
			picks = map[string]string{}
		} else {
			picks, err = sourceSelections(profile, origin, opts)
			if err != nil {
				return err
			}
		}
		if err = saveJSON(filepath.Join(root, "selections.json"), picks); err != nil {
			return err
		}
		if _, err = materialize(profile, filepath.Dir(origin), data, kind == "subscription", opts); err != nil {
			return err
		}
		if err = a.copyGeo(profile, data, filepath.Dir(origin), kind == "subscription", opts); err != nil {
			return err
		}
		if err = writeSource(data, profile, raw, origin, kind); err != nil {
			return err
		}
		cfg, err = independent(profile, port, addr, secret)
		if err != nil {
			return err
		}

	}
	if err = saveJSON(filepath.Join(data, "config.json"), cfg); err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(data, "rules-base.json"), cfg["rules"]); err != nil {
		return err
	}
	if err = a.obtainCore(opts, filepath.Join(root, "mihomo"), system, arch); err != nil {
		return err
	}
	if err = cliBinary(filepath.Join(root, "cli/domino"), system, arch, true); err != nil {
		return err
	}
	if system == runtime.GOOS && arch == runtime.GOARCH {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err = exec.CommandContext(ctx, filepath.Join(root, "mihomo"), "-t", "-d", data, "-f", filepath.Join(data, "config.json")).Run(); err != nil {
			return errors.New("profile validation failed")
		}
	}
	hash, err := fileHash(filepath.Join(root, "cli/domino"))
	if err != nil {
		return err
	}
	manifest := object{"cli_sha256": hash, "platform": system, "arch": arch, "cli_version": version, "shell_env": opts["no-shell-env"] == "", "awaiting_subscription": origin == "", "proxy_port": port, "api_port": api, "test_url": opts["test-url"], "deployment_method": "independent", "requires_source_online": false}
	if origin != "" {
		manifest["source_digest"] = digest(raw)
		manifest["name"] = opts["name"]
	}
	if opts["subscription"] != "" {
		manifest["subscription"] = opts["subscription"]
		manifest["name"] = opts["name"]
	}
	return saveJSON(filepath.Join(root, "manifest.json"), manifest)
}
func (a *app) export(args []string) error {
	opts, pos, err := arguments(args, sourceFlags, sourceValues+" arch output system")
	if err != nil || len(pos) > 0 || opts["output"] == "" || opts["arch"] == "" {
		return errUsage
	}
	system := opts["system"]
	if system == "" {
		system = "linux"
	}
	if opts["subscription"] == "" && opts["source"] == "" {
		opts["source"], err = a.deploymentSource(true)
		if err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "domino-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = a.prepareBundle(dir, system, opts["arch"], opts); err != nil {
		return err
	}
	return pack(dir, a.expand(opts["output"]))
}
