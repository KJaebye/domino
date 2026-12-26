// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"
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
	location, mode, name, state, notice string
	port                                int
	nodes, groups                       int
	online                              bool
}

func (a *app) workspaceInfo(target string) workspaceInfo {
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
	info.state = a.tr("Offline", "接口离线")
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
			info.state = a.tr("Online · exit unchecked", "接口在线 · 出网未检测")
			var data struct{ Proxies map[string]proxy }
			if c.request("GET", "/proxies", nil, &data) == nil {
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
	if cfg.Port > 0 {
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

func (a *app) workspaceHeader(info workspaceInfo, width, height int) []string {
	if width < 1 {
		width = 80
	}
	address := info.location
	if info.port != 0 {
		address += fmt.Sprintf(":%d", info.port)
	}
	if info.mode != "" {
		address += " · " + info.mode
	}
	if info.name != "" {
		address += " · " + info.name
	}
	status := "● " + info.state
	if info.online {
		status += fmt.Sprintf(a.tr(" · %d groups · %d nodes", " · %d 组 · %d 节点"), info.groups, info.nodes)
	}
	meta := []string{"Domino  v" + version, address, status}
	logo := []string{"█▀▄ █▀█ █▄ ▄█ █ █▄ █ █▀█", "█ █ █ █ █ ▀ █ █ █ ▀█ █ █", "▀▀  ▀▀▀ ▀   ▀ ▀ ▀  ▀ ▀▀▀"}
	if width < 78 || height > 0 && height < 14 {
		return []string{fitText(clean(meta[0]+" · "+address), width-1), fitText(clean(status), width-1)}
	}
	for i, line := range logo {
		colored := line
		if os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" {
			colored = "\033[1;36m" + line + "\033[0m"
		}
		meta[i] = "  " + colored + "   " + fitText(clean(meta[i]), width-textWidth(line)-6)
	}
	return meta
}
func (a *app) workspaceBanner(target string) string {
	info := a.workspaceInfo(target)
	width, height, _ := term.GetSize(1)
	fmt.Println(strings.Join(a.workspaceHeader(info, width, height), "\n"))
	if info.notice != "" {
		fmt.Println(fitText(info.notice, width-1))
	}
	return info.notice
}
