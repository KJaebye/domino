// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var defaultExcludes = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}

func (a *app) policy(command string, args []string) error {
	machine := len(args) > 0 && args[len(args)-1] == "--json"
	if machine {
		args = args[:len(args)-1]
	}
	action := "status"
	if len(args) > 1 {
		return errUsage
	}
	if len(args) == 1 {
		action = args[0]
	}

	if action == "status" {
		return a.shellPolicy(action, machine)
	}
	if action != "on" && action != "off" {
		return errUsage
	}
	return a.locked(func() error { return a.shellPolicy(action, machine) })
}

func (a *app) readShellPolicy(action string) (bool, int, error) {
	root := filepath.Dir(a.data)
	path := filepath.Join(root, "shell-policy.json")
	if err := noLinks(root, path); err != nil {
		return false, 0, err
	}
	var policy record
	enabled := false
	if err := read(path, &policy); err == nil {
		if len(policy) != 2 || string(policy["version"]) != "1" || string(policy["enabled"]) != "true" && string(policy["enabled"]) != "false" {
			return false, 0, errors.New("invalid shell policy")
		}
		enabled = string(policy["enabled"]) == "true"
	} else if !os.IsNotExist(err) {
		return false, 0, err
	}
	var config struct {
		Port int `json:"mixed-port"`
	}
	configErr := read(filepath.Join(a.data, "config.json"), &config)
	valid := configErr == nil && config.Port >= 1024 && config.Port <= 65535
	if action != "status" {
		if configErr != nil {
			return false, 0, configErr
		}
		if action == "on" && !valid {
			return false, 0, errors.New("invalid proxy port")
		}
	}
	if !valid {
		config.Port = 0
	}
	return enabled, config.Port, nil
}
func (a *app) shellPolicy(action string, machine bool) error {
	enabled, port, err := a.readShellPolicy(action)
	if err != nil {
		return err
	}
	if action != "status" {
		path := filepath.Join(filepath.Dir(a.data), "shell-policy.json")
		if enabled != (action == "on") {
			enabled = action == "on"
			data, _ := json.Marshal(object{"version": 1, "enabled": enabled})
			if err := save(path, data); err != nil {
				return err
			}
		}
	}
	summary := a.shellSummary(enabled)
	if machine {
		return output(summary)
	}
	available := summary["integration_available"].(bool)

	if enabled {
		fmt.Println(a.tr("Terminal proxy enabled", "终端代理策略已开启"))
		if port != 0 {
			fmt.Printf("  http://127.0.0.1:%d\n", port)
		}
	} else {
		fmt.Println(a.tr("Terminal proxy disabled", "终端代理策略已关闭"))
	}
	if !available {
		fmt.Println(a.tr("Shell integration unavailable", "尚未接入终端"))
	}
	return nil
}

func (a *app) shellSummary(enabled bool) object {
	root := filepath.Dir(a.data)
	available := false
	if file, err := os.Open(filepath.Join(a.prefs, "proxy.env")); err == nil {
		defer file.Close()
		line, _ := bufio.NewReader(file).ReadString('\n')
		info, err := os.Stat(filepath.Join(root, "cli/domino"))

		available = line == "# Managed by Domino shell integration v1\n" && err == nil && info.Mode().IsRegular()
	}

	return object{"version": 1, "enabled": enabled, "scope": "user-policy", "policy_only": true, "current_shell_applied": false, "integration_available": available,
		"note": "Policy only; source ~/.config/domino/proxy.env to activate integration. Existing IDE processes retain their environment."}
}
func routeCount(device string) (int, error) {
	total := 0
	if runtime.GOOS == "darwin" {
		raw, ok := query("/usr/sbin/netstat", "-rn")
		if !ok {
			return 0, errors.New("cannot read TUN routing table")
		}
		for _, line := range strings.Split(raw, "\n") {
			for _, field := range strings.Fields(line) {
				if field == device {
					total++
					break
				}
			}
		}
	} else {
		for _, family := range []string{"-4", "-6"} {
			raw, ok := query("ip", "-j", family, "route", "show", "table", "all", "dev", device)
			if ok {
				var routes []json.RawMessage
				if err := json.Unmarshal([]byte(raw), &routes); err != nil {
					return 0, err
				}
				total += len(routes)
			}
		}
	}
	return total, nil
}

func (a *app) tunSummary() (object, error) {
	path := filepath.Join(filepath.Dir(a.data), "tun-policy.json")
	if err := noLinks(path); err != nil {
		return nil, err
	}
	var policy struct {
		Version int
		Enabled *bool
		Stack   string
		Exclude []string
	}
	if err := read(path, &policy); os.IsNotExist(err) {
		policy.Version = 1
		policy.Enabled = new(bool)
		policy.Stack = "mixed"
		policy.Exclude = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}
	} else if err != nil {
		return nil, err
	}
	if policy.Version != 1 || policy.Enabled == nil || policy.Exclude == nil || len(policy.Exclude) > 128 {
		return nil, errors.New("invalid TUN policy")
	}
	switch policy.Stack {
	case "system", "mixed", "gvisor":
	default:
		return nil, errors.New("invalid TUN stack")
	}
	exclude := []string{}
	seen := map[string]bool{}
	for _, value := range policy.Exclude {
		_, network, err := net.ParseCIDR(value)
		if err != nil {
			return nil, errUsage
		}
		if n, _ := network.Mask.Size(); n == 0 {
			return nil, errors.New("invalid TUN exclusion")
		}
		if !seen[network.String()] {
			exclude = append(exclude, network.String())
			seen[network.String()] = true
		}
	}
	device := "domino-tun"
	if runtime.GOOS == "darwin" {
		device = fmt.Sprintf("utun%d", 100+os.Getuid())
	}
	_, err := net.InterfaceByName(device)
	present := err == nil
	count := 0
	if present {
		count, err = routeCount(device)
		if err != nil {
			return nil, err
		}
	}
	ready := *policy.Enabled && present && count > 0
	return object{"version": 1, "enabled": *policy.Enabled, "stack": policy.Stack, "exclude": exclude, "supported": runtime.GOOS == "darwin" || runtime.GOOS == "linux", "device": device, "interface_present": present, "route_count": count, "ready": ready}, nil
}
func (a *app) tunStatus(machine bool) error {
	summary, err := a.tunSummary()
	if err != nil {
		return err
	}
	if machine {
		return output(summary)
	}
	state := a.tr("Off", "关闭")
	if summary["enabled"] == true {
		state = a.tr("Enabled, waiting for routes", "已开启，等待路由")
	}
	if summary["ready"] == true {
		state = a.tr("Ready", "已就绪")
	}
	fmt.Printf("TUN  %s  ·  %s  ·  %s\n", state, summary["device"], summary["stack"])
	fmt.Println(a.tr("Excluded", "排除网段"), strings.Join(summary["exclude"].([]string), ", "))
	return nil
}
