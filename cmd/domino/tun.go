// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type tunPolicy struct {
	Version int      `json:"version"`
	Enabled bool     `json:"enabled"`
	Stack   string   `json:"stack"`
	Exclude []string `json:"exclude"`
}

func tunDevice() string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("utun%d", 100+os.Getuid())
	}
	return "domino-tun"
}
func upstreamDNS() []string {
	var values []string
	if runtime.GOOS == "darwin" {
		raw, _ := query("/usr/sbin/scutil", "--dns")
		for _, m := range regexp.MustCompile(`nameserver\[\d+\]\s*:\s*(\S+)`).FindAllStringSubmatch(raw, -1) {
			values = append(values, m[1])
		}
	} else {
		for _, path := range []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"} {
			data, _ := os.ReadFile(path)
			for _, line := range strings.Split(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) > 1 && fields[0] == "nameserver" {
					values = append(values, fields[1])
				}
			}
		}
	}
	result := []string{}
	seen := map[string]bool{}
	for _, v := range values {
		ip := net.ParseIP(v)
		if ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() && !seen[v] {
			seen[v] = true
			result = append(result, v)
		}
	}
	return result
}
func applyTun(config object, p tunPolicy, dns []string) error {
	settings := object{"enable": true, "listen": "", "enhanced-mode": "redir-host", "use-hosts": true, "use-system-hosts": true, "ipv6": config["ipv6"] == true, "nameserver": []string{"system"}}
	config["dns"] = settings
	config["tun"] = object{"enable": false}
	delete(config, "sniffer")
	if !p.Enabled {
		return nil
	}
	if len(dns) == 0 {
		return errors.New("no non-loopback DNS resolver available")
	}
	settings["nameserver"] = dns
	excluded := append([]string{"127.0.0.0/8", "169.254.0.0/16", "::1/128", "fe80::/10"}, p.Exclude...)
	tun := object{"enable": true, "device": tunDevice(), "stack": p.Stack, "auto-route": true, "auto-detect-interface": true, "strict-route": false, "dns-mode": "disabled", "dns-hijack": []string{"any:53", "tcp://any:53"}, "route-exclude-address": excluded}
	if runtime.GOOS == "linux" {
		tun["auto-redirect"] = false
		tun["iproute2-table-index"] = 20000 + os.Getuid()%10000
		tun["iproute2-rule-index"] = 10000 + os.Getuid()%10000
	}
	if config["ipv6"] == true {
		tun["inet6-address"] = []string{"fdfe:dcba:9876::1/126"}
	}
	config["tun"] = tun
	config["sniffer"] = object{"enable": true, "sniff": object{"HTTP": object{"ports": []int{80, 8080}}, "TLS": object{"ports": []int{443, 8443}}, "QUIC": object{"ports": []int{443, 8443}}}}
	return nil
}
func (a *app) tunCommand(args []string) error {
	opts, pos, err := arguments(args, "json batch", "stack exclude")
	if err != nil || len(pos) > 1 {
		return errUsage
	}
	if len(pos) == 0 || pos[0] == "status" {
		if opts["stack"] != "" || opts["exclude"] != "" {
			return errUsage
		}
		return a.tunStatus(opts["json"] != "")
	}
	if pos[0] != "on" && pos[0] != "off" {
		return errUsage
	}
	return a.locked(func() error {
		path := filepath.Join(filepath.Dir(a.data), "tun-policy.json")
		policy := tunPolicy{1, false, "mixed", defaultExcludes}
		if err := noLinks(path); err != nil {
			return err
		}
		if err := read(path, &policy); err != nil && !os.IsNotExist(err) {
			return err
		}
		next := policy
		next.Enabled = pos[0] == "on"
		if stack := opts["stack"]; stack != "" {
			next.Stack = stack
		}
		if next.Stack != "mixed" && next.Stack != "gvisor" && next.Stack != "system" {
			return errUsage
		}
		if opts["exclude"] != "" {
			next.Exclude = []string{}
			seen := map[string]bool{}
			for _, cidr := range strings.Split(opts["exclude"], "\n") {
				_, network, e := net.ParseCIDR(cidr)
				if e != nil {
					return errUsage
				}
				if bits, _ := network.Mask.Size(); bits == 0 {
					return errUsage
				}
				if !seen[network.String()] {
					next.Exclude = append(next.Exclude, network.String())
					seen[network.String()] = true
				}
			}
		}
		if len(next.Exclude) > 128 {
			return errUsage
		}
		if policy.Enabled != next.Enabled || opts["exclude"] != "" || opts["stack"] != "" {
			if err := a.transitionTun(path, policy, next, opts["batch"] != ""); err != nil {
				return err
			}
		}
		return a.tunStatus(opts["json"] != "")
	})
}

func (a *app) transitionTun(path string, prev, next tunPolicy, batch bool) error {
	config := filepath.Join(a.data, "config.json")
	original, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	cfg, err := document(original)
	if err != nil {
		return err
	}
	if err = applyTun(cfg, next, upstreamDNS()); err != nil {
		return err
	}
	if next.Enabled && runtime.GOOS == "darwin" {
		for _, key := range []string{"proxy-providers", "rule-providers"} {
			for _, v := range mapping(cfg[key]) {
				p := mapping(v)
				if name := str(p["path"]); name != "" {
					resource, e := localFile(a.data, name)
					if e != nil {
						return e
					}
					p["path"] = resource
				}
			}
		}
	}
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err = a.validate(encoded); err != nil {
		return err
	}
	before := a.service()
	active, _ := before.state()
	if err = before.owned(); err != nil {
		return err
	}
	if err = systemCommand(true, batch, "true"); err != nil {
		return err
	}
	if active {
		if err = before.change("stop", batch); err != nil {
			return err
		}
	}
	apply := func(policy tunPolicy, body []byte, start bool) error {
		if err := save(config, body); err != nil {
			return err
		}
		if err := saveJSON(path, policy); err != nil {
			return err
		}
		if err := a.tunService(policy.Enabled, batch); err != nil {
			return err
		}
		if !start {
			return nil
		}
		if err := a.service().change("start", batch); err != nil {
			return err
		}
		if err := a.ready(); err != nil {
			return err
		}
		if policy.Enabled {
			for i := 0; i < 30; i++ {
				if n, e := routeCount(tunDevice()); e == nil && n > 0 {
					return nil
				}
				time.Sleep(200 * time.Millisecond)
			}
			return errors.New("TUN routes unavailable")
		}
		return nil
	}
	if err = apply(next, encoded, active || next.Enabled); err != nil {
		if a.service().owned() == nil {
			a.service().change("stop", batch)
		}
		if restore := apply(prev, original, active); restore != nil {
			return fmt.Errorf("TUN recovery incomplete: %w", restore)
		}
		return fmt.Errorf("TUN settings rolled back: %w", err)
	}
	return nil
}

func protected(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe privileged runtime path")
	}
	return nil
}

func (a *app) tunService(enable, batch bool) error {
	sudo := func(cmd string, args ...string) error { return systemCommand(true, batch, cmd, args...) }
	dir, err := os.MkdirTemp("", "domino-tun-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if runtime.GOOS == "linux" {
		drop := a.service().path + ".d/50-domino-tun.conf"
		if err = noLinks(filepath.Dir(drop), drop); err != nil {
			return err
		}
		b, err := os.ReadFile(drop)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && !strings.HasPrefix(string(b), "# Managed by Domino TUN v1\n") {
			return errors.New("unmanaged TUN drop-in")
		}
		if enable {
			temp := filepath.Join(dir, "dropin")
			if err = save(temp, []byte("# Managed by Domino TUN v1\n[Service]\nAmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW\nEnvironment=DBUS_SYSTEM_BUS_ADDRESS=unix:path=/nonexistent-domino-tun-bus\nCapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW\n")); err != nil {
				return err
			}
			if err = sudo("install", "-d", "-m", "755", filepath.Dir(drop)); err != nil {
				return err
			}
			if err = sudo("install", "-m", "644", temp, drop); err != nil {
				return err
			}
		} else if err == nil {
			if err = sudo("rm", "-f", drop); err != nil {
				return err
			}
		}
		return sudo("systemctl", "daemon-reload")
	}
	base := "/Library/PrivilegedHelperTools/io.github.kjaebye.domino.tun"
	root := fmt.Sprintf("%s/%d", base, os.Getuid())
	label := fmt.Sprintf("io.github.kjaebye.domino.tun.%d", os.Getuid())
	target := service{label, "system", "/Library/LaunchDaemons/" + label + ".plist", true}
	login := fmt.Sprintf("gui/%d/%s", os.Getuid(), agentLabel)
	for _, path := range []string{base, root, target.path, filepath.Join(root, "managed.json")} {
		if err = protected(path); err != nil {
			return err
		}
	}
	if _, err = os.Stat(root); err == nil {
		var marker struct {
			UID  int
			Home string
		}
		if read(filepath.Join(root, "managed.json"), &marker) != nil || marker.UID != os.Getuid() || marker.Home != a.home {
			return errors.New("unmanaged TUN runtime")
		}
	}
	if _, err = os.Stat(target.path); err == nil {
		if err = target.owned(); err != nil {
			return err
		}
		if err = sudo("rm", "-f", target.path); err != nil {
			return err
		}
	}
	if !enable {
		return systemCommand(false, false, "/bin/launchctl", "enable", login)
	}
	runtimeRoot := filepath.Dir(a.data)
	app := filepath.Join(runtimeRoot, "Domino.app")
	if err = exec.Command("/usr/bin/codesign", "--verify", "--strict", app).Run(); err != nil {
		return err
	}
	if err = sudo("install", "-d", "-m", "755", base); err != nil {
		return err
	}
	if err = sudo("install", "-d", "-m", "755", root); err != nil {
		return err
	}
	marker := filepath.Join(dir, "managed.json")
	if err = saveJSON(marker, object{"uid": os.Getuid(), "home": a.home, "version": 1}); err != nil {
		return err
	}
	if err = sudo("install", "-m", "644", marker, filepath.Join(root, "managed.json")); err != nil {
		return err
	}
	if err = sudo("install", "-m", "755", filepath.Join(runtimeRoot, "mihomo"), filepath.Join(root, "mihomo")); err != nil {
		return err
	}
	if err = sudo("ditto", "--noacl", app, filepath.Join(root, "Domino.app")); err != nil {
		return err
	}
	if err = sudo("chown", "-R", "root:wheel", filepath.Join(root, "Domino.app")); err != nil {
		return err
	}
	if err = sudo("chmod", "-R", "go-w", filepath.Join(root, "Domino.app")); err != nil {
		return err
	}
	data := filepath.Join(root, "data")
	if err = sudo("install", "-d", "-m", "700", data); err != nil {
		return err
	}
	for _, name := range []string{"Country.mmdb", "geoip.dat", "geosite.dat", "geoip.metadb", "ASN.mmdb"} {
		path, e := localFile(a.data, name)
		if e == nil {
			if err = sudo("install", "-m", "600", path, filepath.Join(data, name)); err != nil {
				return err
			}
		}
	}
	spec := launchSpec(target, root, filepath.Join(a.data, "config.json"), filepath.Join(data, "tun.log"))
	tmp := filepath.Join(dir, "daemon.plist")
	if err = plist(tmp, spec); err != nil {
		return err
	}
	if err = sudo("install", "-m", "644", tmp, target.path); err != nil {
		return err
	}
	return systemCommand(false, false, "/bin/launchctl", "disable", login)
}
