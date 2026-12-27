// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const agentLabel = "local.domino.mihomo"

type service struct {
	label, domain, path string
	privileged          bool
}

func (a *app) service() service {
	if runtime.GOOS == "linux" {
		name := filepath.Base(filepath.Dir(a.data)) + ".service"
		return service{name, "", filepath.Join("/etc/systemd/system", name), true}
	}
	var tun struct{ Enabled bool }
	read(filepath.Join(filepath.Dir(a.data), "tun-policy.json"), &tun)
	if tun.Enabled {
		name := fmt.Sprintf("io.github.kjaebye.domino.tun.%d", os.Getuid())
		return service{name, "system", filepath.Join("/Library/LaunchDaemons", name+".plist"), true}
	}
	return service{agentLabel, fmt.Sprintf("gui/%d", os.Getuid()), filepath.Join(a.home, "Library/LaunchAgents", agentLabel+".plist"), false}
}
func (s service) state() (bool, bool) {
	if runtime.GOOS == "linux" {
		// A non-interactive SSH session or minimal Agent environment can
		// lack /usr/bin in PATH even while the system service is running.
		ctl := "systemctl"
		for _, candidate := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
			if info, e := os.Stat(candidate); e == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				ctl = candidate
				break
			}
		}
		_, active := query(ctl, "is-active", "--quiet", s.label)
		_, enabled := query(ctl, "is-enabled", "--quiet", s.label)
		return active, enabled
	}
	live, ok := query("/bin/launchctl", "print", s.domain+"/"+s.label)
	disabled, _ := query("/bin/launchctl", "print-disabled", s.domain)
	_, err := os.Stat(s.path)
	return ok && strings.Contains(live, "state = running"), err == nil && !regexp.MustCompile(`"`+regexp.QuoteMeta(s.label)+`"\s*=>\s*true`).MatchString(disabled)
}
func (s service) owned() error {
	if err := noLinks(s.path); err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(s.path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(b), "# Managed by domino") {
			return errors.New("unmanaged service")
		}
		return nil
	}
	label, ok := query("/usr/bin/plutil", "-extract", "Label", "raw", s.path)
	managed, valid := query("/usr/bin/plutil", "-extract", "DominoManaged", "raw", s.path)
	if !ok || !valid || strings.TrimSpace(label) != s.label || strings.TrimSpace(managed) != "1" {
		return errors.New("missing or unmanaged Domino service")
	}
	return nil
}
func systemCommand(privileged, batch bool, program string, args ...string) error {
	if privileged && os.Geteuid() != 0 {
		args = append([]string{program}, args...)
		if batch {
			args = append([]string{"-n"}, args...)
		}
		program = "sudo"
	}
	cmd := exec.Command(program, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
func (s service) change(action string, batch bool) error {
	if err := s.owned(); err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		// A rapid series of explicit restarts (e.g. switching TUN) can
		// exhaust the unit start quota. Do not change automatic crash limits.
		if action == "start" || action == "restart" {
			if err := systemCommand(true, batch, "systemctl", "reset-failed", s.label); err != nil {
				return err
			}
		}
		return systemCommand(true, batch, "systemctl", action, s.label)
	}
	target := s.domain + "/" + s.label
	launch := func(args ...string) error { return systemCommand(s.privileged, batch, "/bin/launchctl", args...) }
	_, loaded := query("/bin/launchctl", "print", target)
	if action != "start" && loaded {
		if err := launch("bootout", target); err != nil {
			return err
		}
		deadline := time.Now().Add(30 * time.Second)
		for loaded {
			if time.Now().After(deadline) {
				return errors.New("service shutdown timed out")
			}
			time.Sleep(100 * time.Millisecond)
			_, loaded = query("/bin/launchctl", "print", target)
		}
	}
	if action == "stop" {
		return nil
	}
	if loaded {
		return launch("kickstart", target)
	}
	if err := launch("enable", target); err != nil {
		return err
	}
	return launch("bootstrap", s.domain, s.path)
}
func (a *app) ready() error {
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	c.client.Timeout = time.Second
	for i := 0; i < 20; i++ {
		if err = c.request("GET", "/version", nil, nil); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}
func (a *app) serviceCommand(action string, args []string) error {
	lines := 100
	follow, batch := false, false
	for len(args) > 0 {
		switch args[0] {
		case "--batch":
			batch = true
		case "--lines":
			if action != "logs" || len(args) < 2 {
				return errUsage
			}
			lines, _ = strconv.Atoi(args[1])
			args = args[1:]
			if lines < 1 || lines > 10000 {
				return errUsage
			}
		case "--follow":
			if action != "logs" {
				return errUsage
			}
			follow = true
		default:
			return errUsage
		}
		args = args[1:]
	}
	if action == "logs" {
		s := a.service()
		if err := s.owned(); err != nil {
			return err
		}
		if runtime.GOOS == "linux" {
			argv := []string{"-u", s.label, "-n", strconv.Itoa(lines), "--no-pager"}
			if follow {
				argv = append(argv, "-f")
			}
			return a.streamLogs(true, batch, "journalctl", argv...)
		}
		path := filepath.Join(a.home, "Library/Logs/domino/mihomo.log")
		if s.privileged {
			path = fmt.Sprintf("/Library/PrivilegedHelperTools/io.github.kjaebye.domino.tun/%d/data/tun.log", os.Getuid())
		}
		argv := []string{"-n", strconv.Itoa(lines)}
		if follow {
			argv = append(argv, "-f")
		}
		return a.streamLogs(s.privileged, batch, "/usr/bin/tail", append(argv, path)...)
	}
	return a.locked(func() error {
		policy, err := readTunPolicy(filepath.Join(filepath.Dir(a.data), "tun-policy.json"))
		if err != nil {
			return err
		}
		s := a.service()
		if err := s.owned(); err != nil {
			return err
		}
		if action == "stop" {
			if err := a.desktop("off", "", false, batch, false); err != nil {
				return err
			}
		}
		if err := s.change(action, batch); err != nil {
			return err
		}
		if action == "stop" && policy.Enabled {
			if err := a.waitTunState(false); err != nil {
				return err
			}
		}
		if action != "stop" {
			if err := a.ready(); err != nil {
				return err
			}
			if policy.Enabled {
				if err := a.waitTunState(true); err != nil {
					return err
				}
			}
			if err := a.desktop("on", "", false, batch, false); err != nil {
				return err
			}
		}
		summary := map[string]string{"start": a.tr("● Started", "● 已开启"), "stop": a.tr("● Stopped", "● 已关闭"), "restart": a.tr("● Restarted", "● 已重启")}
		humanHeader(a.tr("Runtime status", "运行状态"), summary[action], "32")
		return nil
	})
}

func (a *app) statusJSON(check bool) (object, error) {
	s := a.service()
	active, enabled := s.state()
	var cfg struct {
		Mode      string
		Port      int `json:"mixed-port"`
		Proxies   []json.RawMessage
		Providers map[string]json.RawMessage `json:"proxy-providers"`
	}
	err := read(filepath.Join(a.data, "config.json"), &cfg)
	result := object{"installed": err == nil, "service": s.label, "active": active, "enabled": enabled, "healthy": false, "controller_reachable": false, "exit_checked": false, "exit_checked_at": nil, "cli_build": object{"version": version, "channel": "development"}}
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Arch, Version string
		CLI           string `json:"cli_version"`
		Hash          string `json:"cli_sha256"`
		Pending       bool   `json:"awaiting_subscription"`
		URL           string `json:"test_url"`
	}
	read(filepath.Join(filepath.Dir(a.data), "manifest.json"), &manifest)
	pending := manifest.Pending && len(cfg.Proxies)+len(cfg.Providers) == 0
	result["awaiting_subscription"] = pending
	result["mode"], result["proxy_port"], result["arch"], result["version"] = cfg.Mode, cfg.Port, manifest.Arch, manifest.Version
	result["subscription"] = nil
	var marker struct{ ID string }
	var registry struct{ Items []entryID }
	if read(filepath.Join(a.data, "subscription.json"), &marker) == nil && read(filepath.Join(a.prefs, "subscriptions/index.json"), &registry) == nil {
		for _, item := range registry.Items {
			if item.ID == marker.ID {
				result["subscription"] = item.Name
			}
		}
	}
	if runtime.GOOS == "darwin" {
		result["system_proxy"] = a.proxySummary(cfg.Port)
		result["autostart_scope"] = "user-login"
		if s.privileged {
			result["autostart_scope"] = "system-boot"
		}
	} else {
		result["system_proxy"] = gnomeSummary(cfg.Port)
	}
	var policy struct{ Enabled bool }
	read(filepath.Join(filepath.Dir(a.data), "shell-policy.json"), &policy)
	result["shell_proxy"] = a.shellSummary(policy.Enabled)
	tun, err := a.tunSummary()
	if err != nil {
		tun = object{"enabled": false, "error": "TUN_STATUS_UNAVAILABLE"}
	}
	result["tun"] = tun
	result["runtime_cli_build"] = nil
	if manifest.CLI != "" {
		result["runtime_cli_build"] = object{"version": manifest.CLI, "fingerprint": manifest.Hash}
	}
	if path, e := os.Executable(); e == nil {
		if hash, e := fileHash(path); e == nil {
			result["cli_build"].(object)["fingerprint"] = hash
			result["cli_mismatch"] = manifest.CLI != "" && manifest.CLI != version || manifest.Hash != "" && manifest.Hash != hash
		}
	}
	result["deployment_method"] = "independent"
	result["requires_source_online"] = false
	if !active {
		return result, nil
	}
	c, err := a.connect()
	if err != nil {
		return nil, err
	}
	defer c.client.CloseIdleConnections()
	var info struct{ Version string }
	var live struct{ Mode string }
	if c.request("GET", "/version", nil, &info) != nil || c.request("GET", "/configs", nil, &live) != nil {
		result["check_error"] = "Mihomo controller unreachable"
		return result, nil
	}
	result["version"], result["mode"], result["controller_reachable"] = info.Version, live.Mode, true
	if check && !pending {
		result["exit_checked"], result["exit_checked_at"] = true, time.Now().Format(time.RFC3339)
		country, healthy := probe(cfg.Port, manifest.URL)
		result["healthy"] = healthy
		if country != "" {
			result["exit_country"] = country
		}
	}
	return result, nil
}

type entryID struct{ ID, Name string }
