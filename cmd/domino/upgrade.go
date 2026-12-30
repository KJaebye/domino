// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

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
	if len(args) == 1 && (args[0] == "geo" || args[0] == "mihomo") {
		return a.upgradeResource(args[0])
	}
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
		if auto {
			humanHeader(a.tr("Automatic upgrades", "自动升级"), a.tr("Enabled: running domino checks and installs updates.", "已开启：运行 domino 时检查并自动升级。"), "32")
		} else {
			humanHeader(a.tr("Automatic upgrades", "自动升级"), a.tr("Disabled: running domino only checks and notifies.", "已关闭：运行 domino 时仅检查并提示。"), "33")
		}
		return nil
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "check" {
		return errUsage
	}
	return a.checkUpgrade(len(args) == 0, false)
}

const releaseEndpoint = "https://api.github.com/repos/KJaebye/domino/releases/latest"
const maxReleaseBytes = 1 << 20

var errReleaseUnavailable = errors.New("release check unavailable")

func latestStable(transport http.RoundTripper, timeout time.Duration) (stableRelease, error) {
	var release stableRelease
	client := http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest(http.MethodGet, releaseEndpoint, nil)
	if err != nil {
		return stableRelease{}, errReleaseUnavailable
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Domino/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return stableRelease{}, errReleaseUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxReleaseBytes {
		return stableRelease{}, errReleaseUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBytes+1))
	if err != nil || len(data) > maxReleaseBytes {
		return stableRelease{}, errReleaseUnavailable
	}
	if json.Unmarshal(data, &release) != nil || release.Prerelease == nil || release.Draft == nil || *release.Prerelease || *release.Draft || !stableVersion.MatchString(release.Tag) {
		return stableRelease{}, errReleaseUnavailable
	}
	return release, nil
}

func (a *app) checkUpgrade(install, startup bool) error {
	path, err := runningCLI()
	if err != nil {
		return err
	}
	managed := a.runningRuntime(path)
	canUpgrade := managed || packageLauncher(path) != "" || archiveRoot(path) != ""
	// An explicit upgrade can repair an older runtime offline, even when
	// the package manager already reports the newest application version.
	if install && !startup && !managed {
		var changed bool
		err = a.withUpgradeLock(func() error {
			var syncErr error
			changed, syncErr = a.syncRuntime(path)
			return syncErr
		})
		if err != nil {
			return err
		}
		if changed {
			fmt.Printf(a.tr("Runtime CLI upgraded to %s. Reopen your terminal.\n", "运行环境已升级至 %s，请重新打开终端。\n"), version)
			if !canUpgrade {
				return nil
			}
		}
	}
	apply := a.installUpgrade
	if !canUpgrade {
		apply = nil
	}
	return a.reportUpgrade(os.Stdout, http.DefaultTransport, install, startup, apply)
}

func (a *app) reportUpgrade(out io.Writer, transport http.RoundTripper, install, startup bool, apply func(stableRelease, bool) error) error {
	timeout := 15 * time.Second
	if startup {
		timeout = 2 * time.Second
	}
	release, err := latestStable(transport, timeout)
	tag := release.Tag
	if err != nil {
		msg := a.tr("Update check unavailable. Try domino upgrade check later.", "暂时无法检查新版本，请稍后运行 domino upgrade check。")
		if !startup {
			return errors.New(msg)
		}
		fmt.Fprintln(out)
		width := 0
		if out == os.Stdout && terminalSpacing(nil) {
			width, _ = screenSize()
		}
		for _, line := range wrapDescription(msg, width-3) {
			fmt.Fprintln(out, "  "+style(line, "33"))
		}
		return nil
	}
	latest := strings.TrimPrefix(tag, "v")
	if !newer(tag, version) {
		if !startup {
			fmt.Fprintf(out, a.tr("Current %s · latest stable %s · no upgrade needed\n", "当前版本 %s，最新正式版 %s，无需升级。\n"), version, latest)
		}
		return nil
	}
	if apply == nil {
		if startup {
			fmt.Fprintln(out)
		}
		msg := fmt.Sprintf(a.tr("Version %s available (current %s). Update through the original installer or replace the standalone CLI from the official release.", "发现新版本 %s（当前 %s）。请用原安装工具升级，或从正式发布页更新独立 CLI。"), latest, version)
		msg += "\nhttps://github.com/KJaebye/domino/releases/tag/" + tag
		if install && !startup {
			return errors.New(msg)
		}
		fmt.Fprintln(out, msg)
		return nil
	}
	if startup || !install {
		if startup {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, a.tr("Version %s available (current %s). Run domino upgrade to update.\n", "发现新版本 %s（当前 %s），运行 domino upgrade 下载升级。\n"), latest, version)
		fmt.Fprintln(out, "https://github.com/KJaebye/domino/releases/tag/"+tag)
	}
	if startup {
		install, err = a.autoUpgrade()
		if err != nil {
			return err
		}
	}
	if !install {
		return nil
	}
	if err = apply(release, startup); err != nil {
		return err
	}
	fmt.Fprintf(out, a.tr("Verified Domino %s or newer. The next invocation uses the installed version.\n", "已核验 Domino %s 或更新版本，下次运行生效。\n"), latest)
	return nil
}

func (a *app) installUpgrade(release stableRelease, automatic bool) error {
	path, err := runningCLI()
	if err != nil {
		return err
	}
	return a.withUpgradeLock(func() error {
		if a.runningRuntime(path) || archiveRoot(path) != "" {
			return a.installRuntimeRelease(release, downloadWithRoute)
		}
		inspect := func(program string, args ...string) (string, bool) {
			if len(args) == 1 && args[0] == "--version" {
				return runtimeVersion(program)
			}
			return query(program, args...)
		}
		if e := upgradePackage(path, release.Tag, automatic, inspect, runPackageCommand); e != nil {
			return e
		}
		launcher := packageLauncher(path)
		actual, ok := runtimeVersion(launcher)
		if !ok || !stableVersion.MatchString(strings.TrimSpace(actual)) {
			return errors.New("package version unavailable")
		}
		return a.syncIfInstalled(launcher, strings.TrimSpace(actual))
	})
}

func runPackageCommand(privileged bool, program string, args ...string) error {
	authenticate := program == "sudo" && len(args) == 1 && args[0] == "-v"
	timeout := 10 * time.Minute
	if authenticate {
		timeout = time.Minute
	}
	if privileged && os.Geteuid() != 0 {
		args = append([]string{"-n", program}, args...)
		program = "sudo"
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	// Only the explicit sudo prompt uses the terminal. Package logs may contain credentials.
	if authenticate {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	if err := cmd.Run(); err != nil {
		if authenticate {
			return errors.New("administrator authentication failed")
		}
		return errors.New("package upgrade failed")
	}
	return nil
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

func packageLauncher(path string) string {
	if prefix := wheelPrefix(path); prefix != "" {
		return filepath.Join(prefix, "bin/domino")
	}
	switch {
	case strings.HasPrefix(path, "/opt/homebrew/Cellar/domino/"):
		return "/opt/homebrew/bin/domino"
	case strings.HasPrefix(path, "/usr/local/Cellar/domino/"):
		return "/usr/local/bin/domino"
	case path == "/usr/bin/domino" || strings.HasPrefix(path, "/usr/lib/domino/cli/"):
		return "/usr/bin/domino"
	default:
		return ""
	}
}

func upgradePackage(path, tag string, automatic bool, inspect func(string, ...string) (string, bool), run func(bool, string, ...string) error) error {
	if !stableVersion.MatchString(tag) {
		return errors.New("invalid version")
	}
	launcher := packageLauncher(path)
	if launcher == "" {
		return errors.New("unverified package ownership")
	}
	if launcher == "/usr/bin/domino" {
		owner, ok := inspect("dpkg-query", "-S", path)
		if !ok || !strings.HasPrefix(owner, "domino-proxy: ") {
			return errors.New("unverified package ownership")
		}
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
		if e := run(true, "apt-get", "install", "--yes", "--only-upgrade", "domino-proxy="+strings.TrimPrefix(tag, "v")+"-1"); e != nil {
			return e
		}
	} else if wheelPrefix(path) != "" {
		if err := upgradeWheel(path, tag, inspect, run); err != nil {
			return err
		}
	} else if e := run(false, "brew", "upgrade", "KJaebye/tap/domino"); e != nil {
		return e
	}
	if done, e := installed(); e != nil || !done {
		return errors.New("upgrade could not be verified")
	}
	return nil
}
