// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type snapshot struct {
	Present  bool   `json:"present"`
	Exported bool   `json:"exported"`
	Value    string `json:"value"`
}
type ownership struct {
	Baseline snapshot `json:"baseline"`
	Last     snapshot `json:"last"`
}
type parentState struct {
	Version  int                  `json:"version"`
	App      string               `json:"app"`
	PID      string               `json:"pid"`
	Owned    map[string]ownership `json:"owned"`
	Detached []string             `json:"detached"`
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

var proxyNames = []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY"}

func proxyValue(name string, port int) string {
	switch strings.ToLower(name) {
	case "all_proxy":
		return fmt.Sprintf("socks5h://127.0.0.1:%d", port)
	case "no_proxy":
		return "localhost,127.0.0.1,::1,.local,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"
	default:
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	}
}
func (a *app) syncShell(summary bool) error {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	parts := strings.Split(string(raw), "\x00")
	if summary {
		if len(parts) != 3 {
			return errUsage
		}
		text := parts[1]
		if parts[0] == "manual" {
			text = a.tr("Manual mode", "手动模式")
		}
		if text == "" || text == "unavailable" {
			text = a.tr("Could not verify. Run source ~/.config/domino/proxy.env", "无法确认，请执行 source ~/.config/domino/proxy.env")
		}
		humanRows([2]string{a.tr("Current terminal", "当前终端"), text})
		if terminalSpacing(nil) {
			fmt.Println()
		}
		return nil
	}
	if len(parts) != 38 || parts[0] != "domino-shell-v1" || parts[37] != "" {
		return errUsage
	}
	pid, mode, intent := parts[1], parts[2], parts[3]
	if mode == "manual" && intent == "auto" {
		return nil
	}
	if intent != "auto" && intent != "on" && intent != "off" {
		return errUsage
	}
	root := filepath.Dir(a.data)
	var policy struct {
		Version int
		Enabled *bool
	}
	err = read(filepath.Join(root, "shell-policy.json"), &policy)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && (policy.Version != 1 || policy.Enabled == nil) {
		return errUsage
	}
	enabled := policy.Enabled != nil && *policy.Enabled
	var cfg struct {
		Port int `json:"mixed-port"`
	}
	available := false
	if enabled {
		if err = read(filepath.Join(a.data, "config.json"), &cfg); err != nil {
			return err
		}
		if cfg.Port < 1024 || cfg.Port > 65535 {
			return errUsage
		}
		if conn, e := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port), 100*time.Millisecond); e == nil {
			available = true
			conn.Close()
		}
	}
	var state parentState
	decoded, _ := base64.StdEncoding.DecodeString(parts[4])
	if json.Unmarshal(decoded, &state) != nil || state.App != root || state.Version != 1 || state.Owned == nil {
		state = parentState{Version: 1, App: root, Owned: map[string]ownership{}}
	}
	state.PID = pid
	detached := map[string]bool{}
	for _, name := range state.Detached {
		detached[name] = true
	}
	if intent != "auto" {
		fmt.Println("export DOMINO_SHELL_MODE=auto")
	}
	for i, name := range proxyNames {
		v := parts[5+4*i : 9+4*i]
		actual := snapshot{v[0] == "1", v[1] == "1", v[3]}
		item, owned := state.Owned[name]
		if owned && actual != item.Last || v[2] == "1" {
			delete(state.Owned, name)
			detached[name] = true
			owned = false
		}
		if v[2] == "1" {
			continue
		}
		if !owned && enabled && (intent == "on" || !actual.Present && !detached[name]) {
			item.Baseline = actual
			owned = true
			delete(detached, name)
		}
		if !owned {
			continue
		}
		desired := item.Baseline
		if enabled && available {
			desired = snapshot{true, true, proxyValue(name, cfg.Port)}
		}
		if desired != actual {
			if !desired.Present {
				fmt.Println("unset", name)
			} else if desired.Exported {
				fmt.Printf("export %s=%s\n", name, quote(desired.Value))
			} else {
				fmt.Printf("%s=%s\n_domino_shell_unexport %s\n", name, quote(desired.Value), name)
			}
		}
		if enabled {
			item.Last = desired
			state.Owned[name] = item
		} else {
			delete(state.Owned, name)
		}
	}
	state.Detached = names(detached)
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	fmt.Println("export _DOMINO_SHELL_STATE=" + base64.StdEncoding.EncodeToString(data))
	text := a.tr("Using original proxy settings", "使用原有代理设置")
	switch {
	case enabled && !available:
		text = a.tr("Proxy port unavailable, terminal proxy paused", "代理端口未就绪，终端代理已暂停")
	case len(state.Owned) == len(proxyNames):
		text = a.tr("Domino controls terminal proxies", "Domino 已接管终端代理")
	case len(state.Owned) > 0:
		text = a.tr("Some proxy variables managed", "Domino 已接管部分变量")
	}
	fmt.Println("_DOMINO_SHELL_SUMMARY=" + quote(text))
	return nil
}
