// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

const beginBlock = "# BEGIN domino proxy"
const endBlock = "# END domino proxy"

func stripBlock(text string) (string, error) {
	for _, pair := range [][2]string{{beginBlock, endBlock}, {"# BEGIN robot-clash proxy", "# END robot-clash proxy"}} {
		start, finish := pair[0], pair[1]
		if strings.Count(text, start) > 1 || strings.Count(text, start) != strings.Count(text, finish) {
			return "", errors.New("incomplete shell integration block")
		}
		for strings.Contains(text, start) {
			i, j := strings.Index(text, start), strings.Index(text, finish)
			if i > j || i > 0 && text[i-1] != '\n' {
				return "", errors.New("invalid shell block")
			}
			j += len(finish)
			if j < len(text) && text[j] != '\n' && text[j] != '\r' {
				return "", errors.New("invalid shell block")
			}
			if j < len(text) && text[j] == '\r' {
				j++
			}
			if j < len(text) && text[j] == '\n' {
				j++
			}
			text = text[:i] + text[j:]
		}
	}
	return text, nil
}
func (a *app) integration(remove bool) (changes, error) {
	return a.integrationFor(runtime.GOOS, remove)
}

const vscodeSetup = ".vscode-server/server-env-setup"

func (a *app) integrationFor(platform string, remove bool) (changes, error) {
	files := changes{}
	loader := filepath.Join(a.prefs, "proxy.env")
	if err := noLinks(loader); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(loader)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(b) > 0 && !strings.HasPrefix(string(b), "# Managed by Domino shell integration v1") && !strings.Contains(string(b), beginBlock) {
		if !remove {
			return nil, errors.New("unmanaged proxy.env")
		}
	} else if remove {
		files[loader] = nil
	} else {
		files[loader], err = assets.ReadFile("assets/proxy.env")
		if err != nil {
			return nil, err
		}
	}
	// Installation owns only the default shell for each platform. On removal
	// also clean managed blocks left by older versions in other startup files.
	names := []string{".zshrc"}
	if remove {
		names = []string{".zshrc", ".bashrc", vscodeSetup}
	} else if platform == "linux" {
		names = []string{".bashrc", vscodeSetup}
	}
	for _, name := range names {
		path := filepath.Join(a.home, name)
		if err = noLinks(path, filepath.Dir(path)); err != nil {
			return nil, err
		}
		data, e := os.ReadFile(path)
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		if e != nil && remove {
			continue
		}
		if e != nil && name == vscodeSetup {
			data = []byte("#!/bin/sh\n")
		}
		text, err := stripBlock(string(data))
		if err != nil {
			return nil, err
		}
		if !remove {
			line := "[ ! -r \"$HOME/.config/domino/proxy.env\" ] || . \"$HOME/.config/domino/proxy.env\""
			block := beginBlock + "\n" + line + "\n" + endBlock + "\n"
			if strings.HasPrefix(text, "#!") {
				head, tail, _ := strings.Cut(text, "\n")
				text = head + "\n" + block + tail
			} else {
				text = block + text
			}
		}
		if text != string(data) {
			files[path] = []byte(text)
		}
	}
	return files, nil
}
func writePreserve(path string, body []byte) error {
	info, err := os.Stat(path)
	if body == nil {
		if os.IsNotExist(err) {
			return nil
		}
		return os.Remove(path)
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err = save(path, body); err != nil {
		return err
	}
	if info != nil {
		return os.Chmod(path, info.Mode().Perm())
	}
	if strings.HasSuffix(path, "/"+vscodeSetup) {
		return os.Chmod(path, 0700)
	}
	return nil
}
func (s service) installUnit(a *app, batch bool) error {
	root := filepath.Dir(a.data)
	if runtime.GOOS == "darwin" {
		logs := filepath.Join(a.home, "Library/Logs/domino")
		if err := os.MkdirAll(logs, 0700); err != nil {
			return err
		}
		if err := exec.Command(registerTool, "-f", filepath.Join(root, "Domino.app")).Run(); err != nil {
			return err
		}
		return plist(s.path, launchSpec(s, root, filepath.Join(a.data, "config.json"), filepath.Join(logs, "mihomo.log")))
	}
	current, err := user.Current()
	if err != nil {
		return err
	}
	if strings.ContainsAny(root+current.Username, "\r\n\"%$\\") {
		return errors.New("unsupported systemd path")
	}
	unit := fmt.Sprintf(`# Managed by domino
[Unit]
Description=Standalone Mihomo proxy managed by Domino
Wants=network-online.target
After=network-online.target
[Service]
Type=simple
User=%s
ExecStart="%s/mihomo" -d "%s/data" -f "%s/data/config.json"
Restart=on-failure
RestartSec=3
LimitNOFILE=65536
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
[Install]
WantedBy=multi-user.target
`, current.Username, root, root, root)
	dir, err := os.MkdirTemp("", "domino-unit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "domino.service")
	if err = save(path, []byte(unit)); err != nil {
		return err
	}
	if err = systemCommand(true, batch, "install", "-m", "644", path, s.path); err != nil {
		return err
	}
	if err = systemCommand(true, batch, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return systemCommand(true, batch, "systemctl", "enable", s.label)
}
func (a *app) stage(root string, opts options) error {
	var manifest record
	if err := read(filepath.Join(root, "manifest.json"), &manifest); err != nil {
		return err
	}
	if manifest.text("platform") != runtime.GOOS || manifest.text("arch") != runtime.GOARCH {
		return errors.New("bundle does not match this device")
	}
	if err := checkArch(filepath.Join(root, "mihomo"), runtime.GOOS, runtime.GOARCH); err != nil {
		return err
	}
	if err := stageCLIs(filepath.Join(root, "cli")); err != nil {
		return err
	}
	if err := stageCompletions(filepath.Join(root, "cli")); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		if err := makeApp(root); err != nil {
			return err
		}
	}
	data := filepath.Join(root, "data")
	if _, err := verifySource(filepath.Join(data, "source")); err != nil {
		return err
	}
	path := filepath.Join(data, "config.json")
	var cfg record
	if err := read(path, &cfg); err != nil {
		return err
	}
	if cfg == nil {
		return errors.New("missing profile")
	}
	secret, err := token()
	if err != nil {
		return err
	}
	cfg.put("secret", secret)
	var base []string
	if cfg["rules"] != nil {
		if err = json.Unmarshal(cfg["rules"], &base); err != nil {
			return err
		}
	}
	custom, err := a.customRules()
	if err != nil {
		return err
	}
	cfg["rules"], _ = json.Marshal(combineRules(custom, base))
	if base == nil {
		base = []string{}
	}
	if err = saveJSON(filepath.Join(data, "rules-base.json"), base); err != nil {
		return err
	}
	if err = saveJSON(path, cfg); err != nil {
		return err
	}
	temp := &app{data: data}
	if _, err = temp.connect(); err != nil {
		return err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err = temp.validate(body); err != nil {
		return err
	}
	enabled := opts["no-shell-env"] == "" && string(manifest["shell_env"]) != "false"
	if err = saveJSON(filepath.Join(root, "shell-policy.json"), object{"version": 1, "enabled": enabled && string(manifest["awaiting_subscription"]) != "true"}); err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(root, "tun-policy.json"), object{"version": 1, "enabled": false, "stack": "mixed", "exclude": defaultExcludes}); err != nil {
		return err
	}
	return nil
}
func (a *app) install(args []string) error {
	opts, pos, err := arguments(args, sourceFlags, sourceValues+" bundle")
	if err != nil || len(pos) != 0 {
		return errUsage
	}
	return a.installOptions(opts, nil)
}
func (a *app) installOptions(opts options, source *capturedSource) error {
	var err error
	parent := filepath.Dir(filepath.Dir(a.data))
	if err = os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".domino-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if bundle := opts["bundle"]; bundle != "" {
		if opts["source"] != "" || opts["subscription"] != "" {
			return errUsage
		}
		file := os.Stdin
		if bundle != "-" {
			file, err = os.Open(a.expand(bundle))
			if err != nil {
				return err
			}
			defer file.Close()
		}
		if err = unpack(file, stage); err != nil {
			return err
		}
	} else {
		opts["skip-live"] = "yes"
		if err = a.prepareFrozenBundle(stage, runtime.GOOS, runtime.GOARCH, opts, source); err != nil {
			return err
		}
	}
	if err = a.stage(stage, opts); err != nil {
		return err
	}
	return a.locked(func() error {
		if opts["source"] == "" && opts["subscription"] == "" && opts["bundle"] == "" {
			if _, e := os.Stat(filepath.Join(a.data, "config.json")); e == nil {
				opts["reuse"] = "true"
			} else if !os.IsNotExist(e) {
				return e
			}
		}
		return a.replaceInstallation(stage, opts)
	})
}
func (a *app) replaceInstallation(stage string, opts options) (failure error) {
	s := a.service()
	root := filepath.Dir(a.data)
	batch := opts["batch"] != ""
	if filepath.Base(root) != "domino" || runtime.GOOS == "darwin" && s.privileged {
		return errors.New("disable TUN and migrate legacy runtime before installation")
	}
	if err := noLinks(root, s.path, a.prefs, filepath.Dir(s.path)); err != nil {
		return err
	}
	_, e := os.Stat(root)
	installed := e == nil
	if installed {
		policy, e := readTunPolicy(filepath.Join(root, "tun-policy.json"))
		if e != nil {
			return e
		}
		if policy.Enabled {
			return errors.New("disable TUN before replacing the runtime")
		}
		var previous record
		if e := read(filepath.Join(root, "manifest.json"), &previous); e == nil && newer(previous.text("cli_version"), version) {
			return errors.New("installed CLI is newer")
		}
		if err := s.owned(); err != nil {
			return err
		}
	} else if !os.IsNotExist(e) {
		return e
	} else if _, err := os.Stat(s.path); !os.IsNotExist(err) {
		return errors.New("existing service conflicts with installation")
	}
	var metadata record
	if err := read(filepath.Join(stage, "manifest.json"), &metadata); err != nil {
		return err
	}
	if installed && opts["restore"] == "" && opts["no-shell-env"] == "" {
		if e := copyFile(filepath.Join(root, "shell-policy.json"), filepath.Join(stage, "shell-policy.json"), 0600); e != nil && !os.IsNotExist(e) {
			return e
		}
		if opts["reuse"] != "" {
			var old record
			if e := read(filepath.Join(root, "manifest.json"), &old); e != nil {
				return e
			}
			metadata["shell_env"] = old["shell_env"]
		}
	}
	integrate := opts["no-shell-env"] == "" && string(metadata["shell_env"]) != "false"
	files, err := a.integration(!integrate)
	if err != nil {
		return err
	}
	launcher := filepath.Join(a.home, ".local/bin/domino")
	path, err := runningCLI()
	if err != nil {
		return err
	}
	if !packageOwnsLauncher(path, launcher) {
		if err = noLinks(launcher, filepath.Dir(launcher)); err != nil {
			return err
		}
		old, err := os.ReadFile(launcher)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(old) > 0 && !strings.Contains(string(old), "# Managed by Domino CLI") {
			return errors.New("existing local command is not managed by Domino")
		}
		// Keep the package manager's command first in PATH.
		if packageLauncher(path) == "" {
			files[launcher] = []byte(managedLauncher)
		} else if len(old) > 0 {
			files[launcher] = nil
		}
	}
	before := changes{}
	for path := range files {
		b, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		before[path] = b
	}
	prefs := changes{filepath.Join(a.prefs, "subscriptions/index.json"): nil, filepath.Join(a.prefs, "rules.json"): nil}
	backup, err := a.snapshot(prefs, "install")
	if err != nil {
		return err
	}
	// Publish the journal only after the replacement has passed readiness checks.
	journal := filepath.Join(backup, "files.json")
	pending := filepath.Join(backup, "pending.json")
	if err = os.Rename(journal, pending); err != nil {
		return err
	}
	for name := range prefs {
		b, e := os.ReadFile(name)
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		before[name] = b
	}
	saved := filepath.Join(backup, "runtime")
	active, _ := s.state()
	if installed {
		if err = copyFile(s.path, filepath.Join(backup, "service"), 0600); err != nil {
			return err
		}
		if err = s.change("stop", batch); err != nil {
			return err
		}
		if err = os.Rename(root, saved); err != nil {
			if active {
				s.change("start", batch)
			}
			return err
		}
	}
	defer func() {
		if failure == nil {
			return
		}
		var recovery error
		attempt := func(e error) {
			if e != nil && recovery == nil {
				recovery = e
			}
		}
		if s.owned() == nil {
			attempt(s.change("stop", batch))
		}
		if _, e := os.Stat(root); e == nil {
			attempt(os.Rename(root, filepath.Join(backup, "failed")))
		}
		if installed {
			attempt(os.Rename(saved, root))
		}
		for path, b := range before {
			attempt(writePreserve(path, b))
			if path == launcher && b != nil {
				attempt(os.Chmod(path, 0700))
			}
		}
		if runtime.GOOS == "darwin" {
			if installed {
				attempt(copyFile(filepath.Join(backup, "service"), s.path, 0600))
			} else if s.owned() == nil {
				attempt(os.Remove(s.path))
			}
		} else {
			if installed {
				attempt(systemCommand(true, batch, "install", "-m", "644", filepath.Join(backup, "service"), s.path))
			} else if s.owned() == nil {
				attempt(systemCommand(true, batch, "rm", "-f", s.path))
			}
			attempt(systemCommand(true, batch, "systemctl", "daemon-reload"))
		}
		if active {
			attempt(s.change("start", batch))
		}
		if recovery != nil {
			failure = fmt.Errorf("%w; recovery incomplete, backup %s", failure, backup)
		}
	}()
	if opts["reuse"] != "" {
		if err = reuseRuntime(saved, stage, opts); err != nil {
			return err
		}
	}
	if err = os.Rename(stage, root); err != nil {
		return err
	}
	for path, body := range files {
		if err = writePreserve(path, body); err != nil {
			return err
		}
	}
	if files[launcher] != nil {
		if err = os.Chmod(launcher, 0700); err != nil {
			return err
		}
	}
	if err = s.installUnit(a, batch); err != nil {
		return err
	}
	if err = s.change("start", batch); err != nil {
		return err
	}
	if err = a.ready(); err != nil {
		return err
	}
	if opts["restore"] == "" && opts["reuse"] == "" {
		var picks map[string]string
		if e := read(filepath.Join(root, "selections.json"), &picks); e != nil && !os.IsNotExist(e) {
			return e
		}
		if len(picks) > 0 {
			c, e := a.connect()
			if e != nil {
				return e
			}
			defer c.client.CloseIdleConnections()
			if e = c.reload(filepath.Join(a.data, "config.json"), picks); e != nil {
				return e
			}
		}
	}
	if opts["restore"] == "" && opts["reuse"] == "" {
		var state struct {
			Port    int    `json:"proxy_port"`
			URL     string `json:"test_url"`
			Pending bool   `json:"awaiting_subscription"`
		}
		if e := read(filepath.Join(root, "manifest.json"), &state); e != nil {
			return e
		}
		if !state.Pending {
			if _, ok := probe(state.Port, state.URL); !ok {
				return errors.New("proxy connectivity check failed after installation")
			}
		}
	}
	if restore := opts["restore"]; restore != "" {
		previous, e := a.loadSnapshot(restore)
		if e != nil {
			return e
		}
		for path := range previous {
			if _, ok := prefs[path]; !ok {
				return errors.New("invalid installation backup")
			}
		}
		if err = previous.write(); err != nil {
			return err
		}
	} else if opts["reuse"] == "" {
		if err = a.registerInstalled(opts); err != nil {
			return err
		}
	}
	if installed {
		if _, e := os.Stat(filepath.Join(saved, "cli/domino")); e == nil {
			if err = os.Rename(pending, journal); err != nil {
				return err
			}
		}
	}
	if !a.machine {
		fmt.Println("Domino", version, a.tr("installed", "已安装"))
	}
	return nil
}

func cloneRuntime(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return errors.New("unsafe runtime entry")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, 0600|info.Mode().Perm()&0100)
	})
}
func reuseRuntime(old, stage string, opts options) error {
	data := filepath.Join(stage, "data")
	if err := os.RemoveAll(data); err != nil {
		return err
	}
	if err := cloneRuntime(filepath.Join(old, "data"), data); err != nil {
		return err
	}
	var manifest record
	if err := read(filepath.Join(old, "manifest.json"), &manifest); err != nil {
		return err
	}
	if manifest == nil {
		return errors.New("missing runtime metadata")
	}
	manifest.put("cli_version", version)
	if opts["no-shell-env"] != "" {
		manifest["shell_env"] = json.RawMessage("false")
	}
	if opts["test-url"] != "" {
		manifest.put("test_url", opts["test-url"])
	}
	hash, e := fileHash(filepath.Join(stage, "cli/domino"))
	if e != nil {
		return e
	}
	manifest.put("cli_sha256", hash)
	manifest.put("platform", runtime.GOOS)
	manifest.put("arch", runtime.GOARCH)
	var cfg record
	path := filepath.Join(data, "config.json")
	if err := read(path, &cfg); err != nil {
		return err
	}
	if cfg == nil {
		return errors.New("missing configuration")
	}
	if opts["proxy-port"] != "" {
		cfg["mixed-port"], _ = json.Marshal(opts.number("proxy-port", 0))
		manifest["proxy_port"] = cfg["mixed-port"]
	}
	if opts["api-port"] != "" {
		cfg.put("external-controller", fmt.Sprintf("127.0.0.1:%d", opts.number("api-port", 0)))
		manifest["api_port"], _ = json.Marshal(opts.number("api-port", 0))
	}
	if err := saveJSON(filepath.Join(stage, "manifest.json"), manifest); err != nil {
		return err
	}
	if err := saveJSON(path, cfg); err != nil {
		return err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return (&app{data: data}).validate(body)
}
func (a *app) restoreInstallation(dir string, opts options) error {
	stage, err := os.MkdirTemp(filepath.Dir(filepath.Dir(a.data)), ".domino-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err = cloneRuntime(filepath.Join(dir, "runtime"), stage); err != nil {
		return err
	}
	for _, name := range []string{"cli/domino", "mihomo"} {
		if err = checkArch(filepath.Join(stage, name), runtime.GOOS, runtime.GOARCH); err != nil {
			return err
		}
	}
	data := filepath.Join(stage, "data")
	body, err := os.ReadFile(filepath.Join(data, "config.json"))
	if err != nil {
		return err
	}
	if err = (&app{data: data}).validate(body); err != nil {
		return err
	}
	opts["restore"] = dir
	return a.replaceInstallation(stage, opts)
}

func stageCompletions(dir string) error {
	for _, name := range []string{"completion.bash", "completion.zsh"} {
		b, err := assets.ReadFile("assets/" + name)
		if err != nil {
			return err
		}
		if err = save(filepath.Join(dir, name), b); err != nil {
			return err
		}
	}
	return nil
}
