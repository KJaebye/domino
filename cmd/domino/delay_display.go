// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type delayProgress struct {
	app                                 *app
	mu                                  sync.Mutex
	profiles, finished, total, done, ok int
	last                                time.Time
}

func (p *delayProgress) update(total, done, ok, finished int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.total += total
	p.done += done
	p.ok += ok
	p.finished += finished
	if time.Since(p.last) < 80*time.Millisecond && p.finished != p.profiles {
		return
	}
	if time.Since(p.last) < 80*time.Millisecond && p.done < p.total {
		return
	}
	p.last = time.Now()
	line := ""
	if p.profiles > 0 {
		line = fmt.Sprintf(p.app.tr("Profiles %d/%d  ", "配置 %d/%d  "), p.finished, p.profiles)
	}
	line += fmt.Sprintf(p.app.tr("Nodes %d/%d  Available %d", "节点 %d/%d  可用 %d"), p.done, p.total, p.ok)
	fmt.Fprintf(os.Stderr, "\r\033[2K%s", line)
}
func (p *delayProgress) close() {
	if p != nil && !p.last.IsZero() {
		fmt.Fprint(os.Stderr, "\r\033[2K")
		p.last = time.Time{}
	}
}

// Only use live selections. A temporary core has its own synthetic group.
func selectedDelayNodes(mode string, live map[string]proxy) map[string]bool {
	var roots, groups []string
	switch mode {
	case "direct":
		return map[string]bool{}
	case "global":
		roots = []string{"GLOBAL"}
	case "rule":
		for _, name := range names(live) {
			item := live[name]
			if name == "GLOBAL" || item.All == nil {
				continue
			}
			groups = append(groups, name)
			if selectable(item.Type) {
				roots = append(roots, name)
			}
		}
		if len(roots) == 0 {
			roots = groups
		}
	default:
		return nil
	}
	selected := map[string]bool{}
	for _, name := range roots {
		seen := map[string]bool{}
		for !seen[name] {
			seen[name] = true
			item, ok := live[name]
			if !ok {
				break
			}
			if item.All == nil {
				switch name {
				case "DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS":
				default:
					selected[name] = true
				}
				break
			}
			if item.Now == nil || strings.EqualFold(item.Type, "loadbalance") || strings.EqualFold(item.Type, "load-balance") {
				break
			}
			name = *item.Now
		}
	}
	return selected
}

func (a *app) liveDelayNodes() map[string]bool {
	c, e := a.connect()
	if e != nil {
		return nil
	}
	defer c.client.CloseIdleConnections()
	c.client.Timeout = time.Second
	var cfg struct{ Mode string }
	var live struct{ Proxies map[string]proxy }
	if c.request("GET", "/configs", nil, &cfg) != nil || c.request("GET", "/proxies", nil, &live) != nil {
		return nil
	}
	if c.expandProviders(live.Proxies) != nil {
		return nil
	}
	return selectedDelayNodes(cfg.Mode, live.Proxies)
}

func delayCount(value any) string {
	if b, ok := value.(json.RawMessage); ok {
		if len(b) == 0 || string(b) == "null" {
			return "—"
		}
		return string(b)
	}
	if value == nil {
		return "—"
	}
	return fmt.Sprint(value)
}
func (a *app) printDelay(rows []object, s *subscriptions, summary bool, label string) {
	var table [][]string
	if summary {
		humanHeader(a.tr("Profile connectivity tests", "配置出网检测"), fmt.Sprintf(a.tr("%d profiles · HTTPS checks per node", "%d 个配置 · 逐节点 HTTPS 检测"), len(rows)), "32")
		if len(rows) == 0 {
			fmt.Println(a.tr("No profiles. Use domino catch or domino add first.", "配置库为空，请先用 domino catch 或 domino add 添加配置。"))
			return
		}
		headers := strings.Split(a.tr("Profile\tTotal\tAvailable\tTimeout/unavailable\tStatus", "配置名称\t节点总数\t可用\t超时/不可用\t检测状态"), "\t")
		for _, row := range rows {
			name := clean(str(row["name"]))
			if row["active"] == true {
				name = "● " + name
			}
			status := str(row["message"])
			if status == "" {
				status = a.tr("Tested", "已检测")
			}
			table = append(table, []string{name, delayCount(row["total"]), delayCount(row["available"]), delayCount(row["unavailable"]), status})
		}
		humanTable(headers, table)
		return
	}
	fmt.Println(heading(a.tr("Node latency", "节点测速")))
	current := ""
	for _, item := range s.items {
		if item.text("id") == s.active {
			current = item.text("name")
			break
		}
	}
	var selected map[string]bool
	if label == "" || current == label {
		if label != "" {
			fmt.Println("●", clean(label))
		}
		selected = a.liveDelayNodes()
		if selected == nil {
			fmt.Println(a.tr("Current selection unavailable", "无法读取当前节点，本次不标记"))
		}
	} else {
		if current == "" {
			current = a.tr("Unlinked profile", "未关联配置库的配置")
		}
		fmt.Println(clean(label), a.tr("· Inactive · Currently using", "· 未启用 · 当前使用"), clean(current))
	}
	ok := 0
	for _, row := range rows {
		if row["ok"] == true {
			ok++
		}
	}
	fmt.Printf(a.tr("%d %s · %d available · %d unavailable\n", "%d %s · %d 可用 · %d 超时/不可用\n"), len(rows), a.unit(len(rows), "node", "节点"), ok, len(rows)-ok)
	fmt.Println()
	for _, row := range rows {
		key := str(row["name"])
		name := clean(key)
		if selected[key] {
			name = "● " + name
		}
		delay := a.tr("Timeout/unavailable", "超时/不可用")
		if row["ok"] == true {
			delay = fmt.Sprint(row["delay_ms"], " ms")
		}
		table = append(table, []string{name, delay})
	}
	humanTable([]string{a.tr("Node", "节点名称"), a.tr("Latency", "延迟")}, table)
}
