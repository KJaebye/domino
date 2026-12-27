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

	summaryText, tone := a.tr("● Policy disabled", "● 策略已关闭"), "33"
	if enabled {
		summaryText, tone = a.tr("● Policy enabled", "● 策略已开启"), "32"
	}
	humanHeader(a.tr("Terminal proxy", "终端代理"), summaryText, tone)
	if enabled && port > 0 {
		humanRowsWidth(textWidth(a.tr("Current terminal", "当前终端")), [2]string{a.tr("Proxy address", "代理地址"), fmt.Sprintf("http://127.0.0.1:%d", port)})
	}
	a.shellSummaryPending = a.view == nil && os.Getenv("_DOMINO_PARENT_SYNC") == "v2"
	if available && a.view == nil && !a.shellSummaryPending && terminalSpacing(nil) {
		fmt.Println("  " + style(a.tr("Reload terminal integration with", "请重新加载终端集成"), "33") + "  source ~/.config/domino/proxy.env")
	}
	if !available {
		humanRows([2]string{a.tr("Terminal integration", "终端接入"), a.tr("Full integration not detected; load ~/.config/domino/proxy.env after installation", "未检测到完整接入，安装后请加载 ~/.config/domino/proxy.env")})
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
			// Query both full tables so a missing interface cannot mask an ip error.
			raw, ok := query("ip", "-j", family, "route", "show", "table", "all")
			var routes []struct{ Dev string }
			if !ok || json.Unmarshal([]byte(raw), &routes) != nil || routes == nil {
				return 0, errors.New("cannot read TUN routes")
			}
			for _, route := range routes {
				if route.Dev == device {
					total++
				}
			}
		}
	}
	return total, nil
}

func (a *app) tunSummary() (object, error) {
	path := filepath.Join(filepath.Dir(a.data), "tun-policy.json")
	policy, err := readTunPolicy(path)
	if err != nil {
		return nil, err
	}
	device := tunDevice()
	_, err = net.InterfaceByName(device)
	present := err == nil
	count := 0
	if present {
		count, err = routeCount(device)
		if err != nil {
			return nil, err
		}
	}
	ready := policy.Enabled && present && count > 0
	return object{"version": 1, "enabled": policy.Enabled, "stack": policy.Stack, "exclude": policy.Exclude, "supported": runtime.GOOS == "darwin" || runtime.GOOS == "linux", "device": device, "interface_present": present, "route_count": count, "ready": ready}, nil
}
func (a *app) tunStatus(machine bool) error {
	summary, err := a.tunSummary()
	if err != nil {
		return err
	}
	if machine {
		return output(summary)
	}
	state, tone := a.tr("Disabled", "已关闭"), "33"
	if summary["enabled"] == true {
		state, tone = a.tr("Enabled", "已开启"), "32"
	}
	humanHeader("TUN", state, tone)
	observed := a.tr("Not ready or service stopped", "未就绪或服务已停止")
	if summary["ready"] == true {
		observed = a.tr("Ready", "已就绪")
	}
	rows := [][2]string{{a.tr("Observed state", "实际状态"), observed}}
	if a.verbose || summary["enabled"] == true {
		rows = append(rows, [2]string{a.tr("Device", "网卡"), str(summary["device"])}, [2]string{a.tr("Stack", "协议栈"), str(summary["stack"])}, [2]string{a.tr("Excluded", "排除网段"), strings.Join(summary["exclude"].([]string), ", ")})
	}
	humanRows(rows...)
	return nil
}
