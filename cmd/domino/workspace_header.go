// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"time"
	"unicode"
)

func cellWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200d:
		return 0
	case r >= 0x1100 && (r <= 0x115f || r >= 0x2e80 && r <= 0xa4cf || r >= 0xac00 && r <= 0xd7a3 || r >= 0xf900 && r <= 0xfaff || r >= 0xfe10 && r <= 0xfe6f || r >= 0xff01 && r <= 0xff60 || r >= 0xffe0 && r <= 0xffe6 || r >= 0x1f300 && r <= 0x1faff || r >= 0x20000 && r <= 0x3fffd):
		return 2
	default:
		return 1
	}
}
func textWidth(text string) int {
	n := 0
	for _, r := range text {
		n += cellWidth(r)
	}
	return n
}
func fitText(text string, width int) string {
	if width <= 0 {
		return ""
	}
	if textWidth(text) <= width {
		return text
	}
	n := 0
	for i, r := range text {
		n += cellWidth(r)
		if n >= width {
			return text[:i] + "…"
		}
	}
	return text
}

type workspaceInfo struct {
	location, mode, name, state, notice      string
	port                                     int
	nodes, groups                            int
	online, installed, counted, pending, tun bool
}

func (a *app) workspaceInfo(target string, desktop bool) workspaceInfo {
	if target == "" {
		target = "localhost"
	}
	info := workspaceInfo{location: target, state: a.tr("Not initialized", "未初始化")}
	var cfg struct {
		Port int `json:"mixed-port"`
		Mode string
	}
	if read(filepath.Join(a.data, "config.json"), &cfg) != nil {
		return info
	}
	info.installed = true
	info.state = a.tr("API offline", "接口离线")
	var manifest record
	read(filepath.Join(filepath.Dir(a.data), "manifest.json"), &manifest)
	if desktop {
		if policy, err := readTunPolicy(filepath.Join(filepath.Dir(a.data), "tun-policy.json")); err == nil {
			info.tun = policy.Enabled
		}
	}
	info.port, info.mode = cfg.Port, cfg.Mode
	if s, e := a.subscriptions(); e == nil {
		for _, item := range s.items {
			if item.text("id") == s.active {
				info.name = item.text("name")
			}
		}
	}
	if c, e := a.connect(); e == nil {
		defer c.client.CloseIdleConnections()
		c.client.Timeout = 500 * time.Millisecond
		var live struct{ Mode string }
		if c.request("GET", "/configs", nil, &live) == nil {
			info.online = true
			info.mode = live.Mode
			info.state = a.tr("API online · connectivity not checked", "接口在线 · 出网未检测")
			var data struct{ Proxies map[string]proxy }
			if c.request("GET", "/proxies", nil, &data) == nil {
				info.counted = true
				c.expandProviders(data.Proxies)
				for name, p := range data.Proxies {
					if p.All != nil {
						if name != "GLOBAL" || live.Mode == "global" {
							info.groups++
						}
						continue
					}
					switch name {
					case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
						continue
					}
					info.nodes++
				}
			}
		}
	}
	if string(manifest["awaiting_subscription"]) == "true" && info.online && info.nodes == 0 {
		info.pending = true
		info.state = a.tr("Awaiting subscription", "待添加订阅")
	}
	if desktop && cfg.Port > 0 {
		var summary object
		if runtime.GOOS == "darwin" {
			summary = a.proxySummary(cfg.Port)
		} else {
			summary = gnomeSummary(cfg.Port)
		}
		switch summary["routing"] {
		case "off":
			info.notice = a.tr("System proxy off", "系统代理未开启")
		case "pac":
			info.notice = a.tr("PAC · only Domino traffic shown", "PAC · 仅统计 Domino 流量")
		case "mixed", "other":
			info.notice = fmt.Sprintf(a.tr("System proxy %v · Domino %d", "系统代理 %v · Domino %d"), summary["ports"], cfg.Port)
		}
	}
	return info
}
