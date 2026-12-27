// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"strings"
)

func (a *app) workspaceActions(words []string) ([]string, error) {
	var e error
	if words[0] == "select" {
		return a.selectMenu(words[1:])
	}
	if len(words) == 1 || len(words) == 2 && words[0] == "test" && words[1] == "--config" {
		words, e = a.workspaceMenu(words[0])
		if e != nil || len(words) == 0 {
			return nil, e
		}
	}
	cmd := words[0]
	prompt := func(label string, prefix ...string) ([]string, error) {
		value, e := a.workspaceInput(label)
		if e != nil || value == "" {
			return nil, e
		}
		return append(prefix, value), nil
	}
	if len(words) == 1 {
		if cmd == "add" {
			return prompt(a.tr("Profile name", "配置名称"), cmd)
		}
		if cmd == "nodes" {
			return a.nodeMenu("", "")
		}
	}
	if len(words) == 2 {
		action := words[1]
		switch cmd {
		case "rename":
			return prompt(a.tr("New name", "新配置名称"), words...)
		case "catch":
			if action == "--choose" {
				return []string{cmd}, nil
			}
		case "scan":
			if action == "--source" {
				return prompt(a.tr("Profile path", "配置文件路径"), words...)
			}
		case "uninstall":
			if action == "--confirm" {
				return []string{cmd}, nil
			}
		case "test":
			if action == "--group" || action == "--node" {
				return a.nodeMenu(action, "")
			}
		case "connections":
			if action == "--choose" {
				return a.connectionMenu()
			}
		case "rules":
			switch action {
			case "--search":
				return prompt(a.tr("Search", "搜索关键词"), cmd, "--limit", "20", "--match")
			case "add":
				return prompt(a.tr("Full rule", "完整规则"), words...)
			case "remove":
				rules, e := a.customRules()
				if e != nil {
					return nil, e
				}
				var items []menuItem
				for _, rule := range rules {
					items = append(items, itemFor(rule, cmd, "remove", rule))
				}
				return a.menu(a.tr("Remove rule", "删除规则"), items...)
			}
		}
	}
	if len(words) == 3 {
		if cmd == "nodes" && words[1] == "--group" {
			return a.nodeMenu("", words[2])
		}
		if cmd == "providers" && words[1] == "--kind" {
			return a.providerMenu(words[2])
		}
	}
	return words, nil
}

func (a *app) nodeMenu(action, group string) ([]string, error) {
	c, e := a.connect()
	if e != nil {
		return nil, e
	}
	defer c.client.CloseIdleConnections()
	var data struct{ Proxies map[string]proxy }
	if e = c.request("GET", "/proxies", nil, &data); e != nil {
		return nil, e
	}
	if group == "" {
		var cfg struct{ Mode string }
		if e = c.request("GET", "/configs", nil, &cfg); e != nil {
			return nil, e
		}
		var groups []menuItem
		for _, name := range names(data.Proxies) {
			p := data.Proxies[name]
			if len(p.All) == 0 || name == "GLOBAL" && cfg.Mode != "global" {
				continue
			}
			label := name
			if p.Now != nil {
				label += "  →  " + *p.Now
			}
			groups = append(groups, itemFor(label, name))
		}
		choice, e := a.menu(a.tr("Groups · ", "策略组 · ")+a.profileLabel(), groups...)
		if e != nil || len(choice) == 0 {
			return nil, e
		}
		group = choice[0]
	}
	p, ok := data.Proxies[group]
	if !ok || p.All == nil {
		return nil, errUsage
	}
	if action == "--group" {
		return []string{"test", "--group", group}, nil
	}
	var members []menuItem
	for _, name := range p.All {
		label := "  " + name
		if p.Now != nil && name == *p.Now {
			label = "● " + name
		}
		args := []string{"test", "--node", name}
		if action == "" && selectable(p.Type) {
			args = []string{"select", "--group", group, "--node", name}
		}
		members = append(members, itemFor(label, args...))
	}
	title := a.profileLabel() + " · " + group
	if action != "" || !selectable(p.Type) {
		title = group + a.tr(" · test", " · 检测延迟")
	}
	return a.menu(title, members...)
}

func (a *app) connectionMenu() ([]string, error) {
	c, e := a.connect()
	if e != nil {
		return nil, e
	}
	defer c.client.CloseIdleConnections()
	var data struct{ Connections []object }
	if e = c.request("GET", "/connections", nil, &data); e != nil {
		return nil, e
	}
	var items []menuItem
	for _, row := range data.Connections {
		id := str(row["id"])
		if id == "" {
			continue
		}
		meta := mapping(row["metadata"])
		host := str(meta["host"])
		if host == "" {
			host = str(meta["destinationIP"])
		}
		label := fmt.Sprintf("%s:%v  %s  %s  %s", host, meta["destinationPort"], str(meta["process"]), str(row["rule"]), id)
		items = append(items, itemFor(label, "connections", "--close", id))
	}
	return a.menu(a.tr("Close connection", "关闭连接"), items...)
}

func (a *app) providerMenu(kind string) ([]string, error) {
	path := "/providers/proxies"
	if kind == "rule" {
		path = "/providers/rules"
	} else if kind != "proxy" {
		return nil, errUsage
	}
	c, e := a.connect()
	if e != nil {
		return nil, e
	}
	defer c.client.CloseIdleConnections()
	var data struct{ Providers map[string]object }
	if e = c.request("GET", path, nil, &data); e != nil {
		return nil, e
	}
	var items []menuItem
	for _, name := range names(data.Providers) {
		p := data.Providers[name]
		vehicle := str(p["vehicleType"])
		count := p["ruleCount"]
		if kind == "proxy" {
			count = len(sequence(p["proxies"]))
		}
		label := fmt.Sprintf("%s  ·  %v  ·  %s  %s", name, count, vehicle, str(p["updatedAt"]))
		var args []string
		if strings.EqualFold(vehicle, "http") || strings.EqualFold(vehicle, "file") {
			args = []string{"providers", "--kind", kind, "--update", name}
		}
		items = append(items, itemFor(label, args...))
	}
	return a.menu(a.tr("Providers · Enter to update", "集合 · 回车更新"), items...)
}

// Resolve the node first. A shared node then needs a separate group choice.
func (a *app) selectMenu(args []string) ([]string, error) {
	opts, pos, e := arguments(args, "", "group node")
	if e != nil || len(pos) > 1 || len(pos) == 1 && opts["node"] != "" {
		return nil, errUsage
	}
	query := opts["node"]
	if len(pos) == 1 {
		query = pos[0]
	}
	c, e := a.connect()
	if e != nil {
		return nil, e
	}
	defer c.client.CloseIdleConnections()
	var live struct{ Proxies map[string]proxy }
	if e = c.request("GET", "/proxies", nil, &live); e != nil {
		return nil, e
	}
	var cfg struct{ Mode string }
	if e = c.request("GET", "/configs", nil, &cfg); e != nil {
		return nil, e
	}
	var groups []string
	for _, g := range names(live.Proxies) {
		p := live.Proxies[g]
		if len(p.All) == 0 || !selectable(p.Type) {
			continue
		}
		if opts["group"] != "" {
			if g == opts["group"] {
				groups = []string{g}
				break
			}
			if !strings.Contains(strings.ToLower(g), strings.ToLower(opts["group"])) {
				continue
			}
		} else if g == "GLOBAL" {
			if cfg.Mode == "global" {
				groups = []string{g}
				break
			}
			continue
		}
		groups = append(groups, g)
	}
	if len(groups) == 0 || opts["group"] != "" && len(groups) != 1 {
		return nil, fmt.Errorf("%s", a.tr("Specify a unique selectable group", "请填写唯一的手动策略组名称"))
	}
	chooseGroup := func(gs []string) (string, error) {
		if len(gs) == 1 {
			return gs[0], nil
		}
		return a.pick(a.tr("Choose group", "选择策略组"), gs)
	}
	if query == "" {
		group, err := chooseGroup(groups)
		if err != nil || group == "" {
			return nil, err
		}
		return a.nodeMenu("", group)
	}
	eligible := map[string][]string{}
	var matches []string
	for _, g := range groups {
		for _, n := range live.Proxies[g].All {
			if !strings.Contains(strings.ToLower(n), strings.ToLower(query)) {
				continue
			}
			if len(eligible[n]) == 0 {
				matches = append(matches, n)
			}
			eligible[n] = append(eligible[n], g)
		}
	}
	if len(eligible[query]) > 0 {
		matches = []string{query}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("%s", a.tr("No matching node. Use /nodes to see names.", "没有匹配的节点，请用 /nodes 查看名称。"))
	}
	node := matches[0]
	if len(matches) > 1 {
		var choices []menuItem
		for _, n := range matches {
			choices = append(choices, itemFor(n, "select", "--node", n))
		}
		selected, err := a.menu(a.tr("Choose node", "选择节点"), choices...)
		if err != nil || len(selected) == 0 {
			return nil, err
		}
		node = selected[2]
	}
	g, err := chooseGroup(eligible[node])
	if err != nil || g == "" {
		return nil, err
	}
	return []string{"select", "--group", g, "--node", node}, nil
}
