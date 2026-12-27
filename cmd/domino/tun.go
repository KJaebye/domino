// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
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

func tunExclusions(values []string) ([]string, error) {
	if values == nil || len(values) > 128 {
		return nil, errUsage
	}
	out := []string{}
	seen := map[string]bool{}
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			address, e := netip.ParseAddr(value)
			if e != nil || address.Zone() != "" {
				return nil, errUsage
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if prefix.Bits() == 0 {
			return nil, errUsage
		}
		name := prefix.Masked().String()
		if !seen[name] {
			out = append(out, name)
			seen[name] = true
		}
	}
	return out, nil
}

func readTunPolicy(path string) (tunPolicy, error) {
	if err := noLinks(path); err != nil {
		return tunPolicy{}, err
	}
	var raw record
	if err := read(path, &raw); os.IsNotExist(err) {
		return tunPolicy{1, false, "mixed", append([]string{}, defaultExcludes...)}, nil
	} else if err != nil {
		return tunPolicy{}, err
	}
	invalid := errors.New("invalid TUN policy")
	flag := string(raw["enabled"])
	stack := raw.text("stack")
	var values []string
	if len(raw) != 4 || string(raw["version"]) != "1" || (flag != "true" && flag != "false") || (stack != "mixed" && stack != "system" && stack != "gvisor") || json.Unmarshal(raw["exclude"], &values) != nil {
		return tunPolicy{}, invalid
	}
	exclude, err := tunExclusions(values)
	if err != nil {
		return tunPolicy{}, invalid
	}
	return tunPolicy{1, flag == "true", stack, exclude}, nil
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
	return resolverAddresses(values)
}
func resolverAddresses(values []string) []string {
	result := []string{}
	seen := map[string]bool{}
	for _, value := range values {
		ip, err := netip.ParseAddr(value)
		if err != nil || ip.IsLoopback() || ip.Unmap().IsUnspecified() || ip.IsMulticast() {
			continue
		}
		name := ip.String()
		if ip.Is6() {
			name = "[" + name + "]"
		}
		if !seen[name] {
			result = append(result, name)
			seen[name] = true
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
		policy, err := readTunPolicy(path)
		if err != nil {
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
			next.Exclude, err = tunExclusions(strings.Split(opts["exclude"], "\n"))
			if err != nil {
				return err
			}
		}
		if policy.Enabled == next.Enabled && policy.Stack == next.Stack && strings.Join(policy.Exclude, "\n") == strings.Join(next.Exclude, "\n") {
			return a.tunStatus(opts["json"] != "")
		}
		if next.Enabled && !policy.Enabled {
			if err := checkTunAvailability(); err != nil {
				return err
			}
		}

		if err := a.transitionTun(path, policy, next, opts["batch"] != ""); err != nil {
			return err
		}
		return a.tunStatus(opts["json"] != "")
	})
}

func checkTunAvailability() error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, dev := range interfaces {
		if dev.Name == tunDevice() {
			return errors.New("TUN device already in use")
		}
	}
	if runtime.GOOS == "linux" {
		return checkTunTables(query)
	}
	return nil
}

func checkTunTables(inspect func(string, ...string) (string, bool)) error {
	index := os.Getuid() % 10000
	for _, family := range []string{"-4", "-6"} {
		for _, args := range [][]string{{"-j", family, "rule", "show"}, {"-j", "-N", family, "route", "show", "table", "all"}} {
			raw, ok := inspect("ip", args...)
			var entries []struct {
				Table    any
				Priority int
			}
			if !ok || json.Unmarshal([]byte(raw), &entries) != nil || entries == nil {
				return errors.New("cannot verify TUN routing table")
			}
			for _, entry := range entries {
				if fmt.Sprint(entry.Table) == fmt.Sprint(20000+index) || entry.Priority >= 10000+index && entry.Priority <= 10020+index {
					return errors.New("TUN routing table or rule already in use")
				}
			}
		}
	}
	return nil
}

// A TUN backup includes service policy and must not be picked up by the
// profile rollback command, which cannot change privileged service state.
func (a *app) backupTun(config, policy []byte) (string, error) {
	root := a.backups()
	if err := noLinks(root); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, "tun-")
	if err != nil {
		return "", err
	}
	if err = save(filepath.Join(dir, "config.json"), config); err == nil && policy != nil {
		err = save(filepath.Join(dir, "tun-policy.json"), policy)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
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
	var picks map[string]string
	if active {
		c, e := a.connect()
		if e != nil {
			return e
		}
		defer c.client.CloseIdleConnections()
		picks, e = c.selections()
		if e != nil {
			return e
		}
	}
	rollback := changes{config: original}
	oldPolicy, e := os.ReadFile(path)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	rollback[path] = oldPolicy
	files := changes{config: encoded}
	if err = files.put(path, next); err != nil {
		return err
	}
	if err = systemCommand(true, batch, "true"); err != nil {
		return err
	}
	backup, e := a.backupTun(original, oldPolicy)
	if e != nil {
		return e
	}
	stop := func() error {
		s := a.service()
		if err := s.owned(); err != nil {
			return err
		}
		policy, e := readTunPolicy(path)
		if e != nil {
			return e
		}
		if err := s.change("stop", batch); err != nil {
			return err
		}
		if policy.Enabled {
			return a.waitTunState(false)
		}
		return nil
	}
	start := func(enabled bool) error {
		if err := a.service().change("start", batch); err != nil {
			return err
		}
		if err := a.ready(); err != nil {
			return err
		}
		if enabled {
			if err := a.waitTunState(true); err != nil {
				return err
			}
		}
		c, e := a.connect()
		if e != nil {
			return e
		}
		defer c.client.CloseIdleConnections()
		return c.restoreSelections(picks)
	}
	prepare := func(enabled bool) error { return a.tunService(enabled, batch) }
	if err = applyTunTransition(active, prev.Enabled, next.Enabled, files, rollback, stop, prepare, start); err != nil {
		return fmt.Errorf("%w (backup %s)", err, filepath.Base(backup))
	}
	return nil
}

func (a *app) waitTunState(enabled bool) error {
	var c *controller
	if enabled {
		var err error
		c, err = a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		c.client.Timeout = time.Second
	}
	var failure error
	deadline := time.Now().Add(6 * time.Second)
	for {
		failure = verifyTunState(enabled, c, net.Interfaces, routeCount, query)
		if failure == nil || time.Now().After(deadline) {
			return failure
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func verifyTunState(enabled bool, c *controller, interfaces func() ([]net.Interface, error), routes func(string) (int, error), inspect func(string, ...string) (string, bool)) error {
	devices, err := interfaces()
	if err != nil {
		return err
	}
	present := false
	for _, device := range devices {
		if device.Name == tunDevice() {
			present = true
		}
	}
	count, err := routes(tunDevice())
	if err != nil {
		return err
	}
	if !enabled {
		if present || count != 0 {
			return errors.New("TUN device or routes remain after stop")
		}
		if runtime.GOOS == "linux" {
			return checkTunTables(inspect)
		}
		return nil
	}
	if !present || count == 0 {
		return errors.New("TUN interface or routes unavailable")
	}
	var live struct {
		Tun struct {
			Enable  bool
			DNSMode string `json:"dns-mode"`
		}
	}
	if err = c.request("GET", "/configs", nil, &live); err != nil {
		return err
	}
	if !live.Tun.Enable || live.Tun.DNSMode != "disabled" {
		return errors.New("cannot confirm TUN with dns-mode disabled")
	}
	return nil
}

// Only restart a running service. Restore the exact previous files, including
// the absence of a policy on older installations, before restoring its service.
func applyTunTransition(active, previous, next bool, files, rollback changes, stop func() error, prepare, start func(bool) error) error {
	if active {
		if err := stop(); err != nil {
			return err
		}
	}
	started := false
	apply := func(changeset changes, enabled bool) error {
		if err := changeset.write(); err != nil {
			return err
		}
		if err := prepare(enabled); err != nil {
			return err
		}
		if !active {
			return nil
		}
		started = true
		return start(enabled)
	}
	if err := apply(files, next); err != nil {
		if started {
			if e := stop(); e != nil {
				return fmt.Errorf("TUN recovery incomplete: %w", e)
			}
		}
		if e := apply(rollback, previous); e != nil {
			return fmt.Errorf("TUN recovery incomplete: %w", e)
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
