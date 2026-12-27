// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type options map[string]string

func parse(command string, args []string) (options, error) {
	allowed := map[string]string{
		"mode": "set", "log": "set", "log-level": "set", "nodes": "group", "select": "group node",
		"providers": "kind update", "rules": "limit match", "connections": "close all",
	}
	opts := options{}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if command == "log" && !strings.HasPrefix(arg, "-") && opts["set"] == "" {
			opts["set"] = arg
			continue
		}
		if !strings.HasPrefix(arg, "--") {
			return nil, errUsage
		}
		key := arg[2:]
		if key == "" || strings.ContainsAny(key, " =") || opts[key] != "" {
			return nil, errUsage
		}
		if key == "json" && command != "select" {
			opts[key] = "yes"
			continue
		}
		if !strings.Contains(" "+allowed[command]+" ", " "+key+" ") {
			return nil, errUsage
		}
		if key == "all" {
			opts[key] = "yes"
			continue
		}
		if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "--") {
			return nil, errUsage
		}
		opts[key] = args[0]
		args = args[1:]
	}
	if command == "select" && (opts["group"] == "" || opts["node"] == "") {
		return nil, errUsage
	}
	if opts["all"] != "" && opts["close"] != "" {
		return nil, errUsage
	}
	return opts, nil
}

func (a *app) manage(command string, args []string) error {
	opts, err := parse(command, args)
	if err != nil {
		return err
	}
	run := func() error {
		c, err := a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		switch command {
		case "mode", "log", "log-level":
			if command == "log" {
				command = "log-level"
			}
			return a.option(c, command, opts["set"], opts["json"] != "")
		case "nodes", "select":
			return c.nodes(opts)
		case "connections":
			return c.connections(opts)
		case "rules":
			return c.rules(opts)
		case "providers":
			return c.providers(opts)
		}
		return errUsage
	}
	if opts["set"] != "" || command == "select" || opts["update"] != "" {
		return a.locked(run)
	}
	return run()
}

type proxy struct {
	Name      string
	Provider  string `json:"provider-name"`
	delayPath string
	Type      string
	All       []string
	Now       *string
}

func names[T any](items map[string]T) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func segment(name string) (string, error) {
	if name == "" || name == "." || name == ".." {
		return "", errors.New("invalid resource name")
	}
	return url.PathEscape(name), nil
}

func (c *controller) nodes(opts options) error {
	var result struct{ Proxies map[string]proxy }
	if err := c.request("GET", "/proxies", nil, &result); err != nil {
		return err
	}
	group := opts["group"]
	if group != "" && result.Proxies[group].All == nil {
		return errors.New("unknown proxy group")
	}
	if node := opts["node"]; node != "" {
		item := result.Proxies[group]
		if !selectable(item.Type) {
			return errors.New("automatic proxy group")
		}
		found := false
		for _, choice := range item.All {
			if node == choice {
				found = true
			}
		}
		if !found {
			return errors.New("node outside selected group")
		}
		if item.Now == nil || *item.Now != node {
			key, err := segment(group)
			if err != nil {
				return err
			}
			route := "/proxies/" + key
			if err = c.request("PUT", route, object{"name": node}, nil); err != nil {
				return err
			}
			var current proxy
			if err = c.request("GET", route, nil, &current); err != nil {
				return err
			}
			if current.Now == nil || *current.Now != node {
				return errors.New("selection not confirmed")
			}
		}
		humanHeader(c.owner.tr("Node selection", "节点选择"), "● "+clean(group)+" → "+clean(node), "32")
		return nil
	}
	var config struct{ Mode string }
	if err := c.request("GET", "/configs", nil, &config); err != nil {
		return err
	}
	if err := c.expandProviders(result.Proxies); err != nil {
		return err
	}
	groups, nodes := []object{}, []object{}
	for _, name := range names(result.Proxies) {
		p := result.Proxies[name]
		if group != "" && name != group {
			continue
		}
		if p.All != nil {
			if name == "GLOBAL" && group == "" && config.Mode != "global" {
				continue
			}
			groups = append(groups, object{"name": name, "type": p.Type, "current": p.Now, "choices": p.All, "selectable": selectable(p.Type)})
		} else {
			switch name {
			case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
				continue
			}
			nodes = append(nodes, object{"name": name, "type": p.Type})
		}
	}
	if opts["json"] != "" {
		return output(object{"mode": config.Mode, "groups": groups, "nodes": nodes})
	}
	a := c.owner
	mode := map[string]string{"rule": a.tr("Rule mode", "规则模式"), "global": a.tr("Global mode", "全局模式"), "direct": a.tr("Direct mode", "直连模式")}[config.Mode]
	humanHeader(a.tr("Nodes", "节点"), fmt.Sprintf(a.tr("%s  ·  %d groups  ·  %d nodes", "%s  ·  %d 策略组  ·  %d 节点"), mode, len(groups), len(nodes)), "32")
	details := [][2]string{{a.tr("Current profile", "当前配置"), a.profileLabel()}}
	used := map[string][]string{}
	for _, g := range groups {
		name := str(g["name"])
		if selected := g["current"].(*string); selected != nil {
			used[*selected] = append(used[*selected], name)
			chain := []string{name}
			visited := map[string]bool{name: true}
			for node := *selected; !visited[node]; {
				chain = append(chain, node)
				visited[node] = true
				next := result.Proxies[node].Now
				if next == nil {
					break
				}
				node = *next
			}
			label := ""
			if len(details) == 1 {
				label = a.tr("Current proxy", "当前代理")
				if group != "" {
					label = a.tr("Group selection", "组内当前选择")
				}
			}
			if group != "" || g["selectable"] == true || len(groups) == 1 {
				details = append(details, [2]string{label, strings.Join(chain, " → ")})
			}
		}
	}
	if len(details) == 1 {
		details = append(details, [2]string{a.tr("Current proxy", "当前代理"), a.tr("Unknown", "无法确定")})
	}
	humanRows(details...)
	if group != "" {
		fmt.Println()
		for _, choice := range result.Proxies[group].All {
			if len(used[choice]) > 0 {
				fmt.Println(style("  * "+clean(choice), "32"))
			} else {
				fmt.Println("    " + clean(choice))
			}
		}
	}
	if len(nodes) > 0 {
		fmt.Println()
		headers := []string{a.tr("Node name", "节点名称"), a.tr("Protocol", "协议")}
		if a.verbose {
			headers = append(headers, a.tr("Selected by", "当前选中该节点的策略组"))
		}
		table := [][]string{}
		for _, node := range nodes {
			name := str(node["name"])
			mark := "  "
			if len(used[name]) > 0 {
				mark = "* "
			}
			row := []string{mark + name, str(node["type"])}
			if a.verbose {
				row = append(row, strings.Join(used[name], "、"))
			}
			table = append(table, row)
		}
		humanTable(headers, table)
	}
	return nil
}

func selectable(t string) bool {
	return strings.EqualFold(t, "select") || strings.EqualFold(t, "selector")
}

func (c *controller) connections(opts options) error {
	if opts["close"] != "" || opts["all"] != "" {
		route, id := "/connections", "all"
		if opts["close"] != "" {
			id = opts["close"]
			key, err := segment(id)
			if err != nil {
				return err
			}
			route += "/" + key
		}
		if err := c.request("DELETE", route, nil, nil); err != nil {
			return err
		}
		if opts["json"] != "" {
			return output(object{"closed": id})
		}
		fmt.Println("Closed", clean(id))
		return nil
	}
	var data struct {
		UploadTotal, DownloadTotal uint64
		Connections                []object
	}
	if err := c.request("GET", "/connections", nil, &data); err != nil {
		return err
	}
	rows := []object{}
	if opts["json"] == "" {
		humanHeader(c.owner.tr("Connections", "连接"), fmt.Sprintf(c.owner.tr("%d active connections", "%d 个活跃连接"), len(data.Connections)), "32")
	}
	for _, item := range data.Connections {
		meta, _ := item["metadata"].(map[string]any)
		host, _ := meta["host"].(string)
		if host == "" {
			host, _ = meta["destinationIP"].(string)
		}
		row := object{"host": host, "port": meta["destinationPort"], "network": meta["network"], "process": meta["process"]}
		for _, field := range []string{"id", "rule", "chains", "upload", "download"} {
			row[field] = item[field]
		}
		rows = append(rows, row)
		if opts["json"] == "" {
			fmt.Println("  " + clean(fmt.Sprint(row["id"], " ", host, ":", row["port"], " ", row["rule"], " ", row["chains"])))
		}
	}
	if opts["json"] != "" {
		return output(object{"connections": rows, "uploadTotal": data.UploadTotal, "downloadTotal": data.DownloadTotal})
	}
	fmt.Printf("↑ %d B   ↓ %d B\n", data.UploadTotal, data.DownloadTotal)
	return nil
}

func (c *controller) rules(opts options) error {
	limit := 50
	if opts["limit"] != "" {
		limit, _ = strconv.Atoi(opts["limit"])
	}
	if limit < 1 || limit > 100000 {
		return errors.New("limit must be 1–100000")
	}
	var data struct{ Rules []object }
	if err := c.request("GET", "/rules", nil, &data); err != nil {
		return err
	}
	match := strings.ToLower(opts["match"])
	rows := []object{}
	total := 0
	for _, rule := range data.Rules {
		if match != "" {
			b, _ := json.Marshal(rule)
			if !strings.Contains(strings.ToLower(string(b)), match) {
				continue
			}
		}
		total++
		if total <= limit {
			rows = append(rows, rule)
		}
	}
	if opts["json"] != "" {
		return output(object{"rules": rows, "total": total})
	}
	a := c.owner
	humanHeader(a.tr("Routing rules", "分流规则"), fmt.Sprintf(a.tr("%d matches  ·  showing %d", "%d 条匹配  ·  显示 %d 条"), total, len(rows)), "32")
	var table [][]string
	for _, row := range rows {
		table = append(table, []string{str(row["type"]), str(row["payload"]), str(row["proxy"])})
	}
	humanTable([]string{a.tr("Type", "类型"), a.tr("Match", "匹配内容"), a.tr("Policy", "策略")}, table)
	return nil
}

func (c *controller) providers(opts options) error {
	route := "/providers/proxies"
	switch opts["kind"] {
	case "rule":
		route = "/providers/rules"
	case "", "proxy":
	default:
		return errUsage
	}
	var data struct{ Providers map[string]object }
	if err := c.request("GET", route, nil, &data); err != nil {
		return err
	}
	if name := opts["update"]; name != "" {
		vehicle, _ := data.Providers[name]["vehicleType"].(string)
		if !strings.EqualFold(vehicle, "http") && !strings.EqualFold(vehicle, "file") {
			return errors.New("provider cannot be updated")
		}
		key, err := segment(name)
		if err != nil {
			return err
		}
		c.client.Timeout = 60 * time.Second
		if err = c.request("PUT", route+"/"+key, nil, nil); err != nil {
			return err
		}
		data.Providers = nil
		if err = c.request("GET", route, nil, &data); err != nil {
			return err
		}
	}
	rows := []object{}
	for _, name := range names(data.Providers) {
		item := data.Providers[name]
		count := item["ruleCount"]
		if opts["kind"] != "rule" {
			items, _ := item["proxies"].([]any)
			count = len(items)
		}
		rows = append(rows, object{"name": name, "count": count, "type": item["type"], "vehicleType": item["vehicleType"], "updatedAt": item["updatedAt"]})
	}
	if opts["json"] != "" {
		return output(rows)
	}
	a := c.owner
	title := a.tr("Node providers", "节点集合")
	if opts["kind"] == "rule" {
		title = a.tr("Rule providers", "规则集合")
	}
	humanHeader(title, fmt.Sprintf(a.tr("%d providers", "%d 个集合"), len(rows)), "32")
	var table [][]string
	for _, row := range rows {
		table = append(table, []string{str(row["name"]), fmt.Sprint(row["count"]), str(row["vehicleType"]), str(row["updatedAt"])})
	}
	humanTable([]string{a.tr("Name", "名称"), a.tr("Count", "数量"), a.tr("Type", "类型"), a.tr("Updated", "更新时间")}, table)
	return nil
}

func (c *controller) expandProviders(live map[string]proxy) error {
	missing := false
	for _, item := range live {
		for _, name := range item.All {
			if _, ok := live[name]; !ok {
				missing = true
				break
			}
		}
	}
	if !missing {
		return nil
	}
	var data struct {
		Providers map[string]struct {
			VehicleType string
			Proxies     []proxy
		}
	}
	if err := c.request("GET", "/providers/proxies", nil, &data); err != nil {
		if err.Error() == "Mihomo HTTP 404" {
			return nil
		}
		return err
	}
	members := map[string][]proxy{}
	for _, name := range names(data.Providers) {
		entry := data.Providers[name]
		for _, node := range entry.Proxies {
			if old, ok := live[node.Name]; ok && (old.Provider == name || strings.EqualFold(entry.VehicleType, "compatible")) {
				continue
			}
			p, e := segment(name)
			if e != nil {
				continue
			}
			n, e := segment(node.Name)
			if e != nil {
				continue
			}
			node.Provider = name
			node.delayPath = "/providers/proxies/" + p + "/" + n + "/healthcheck"
			members[node.Name] = append(members[node.Name], node)
		}
	}
	for name, nodes := range members {
		_, collision := live[name]
		for _, node := range nodes {
			label := name
			if collision || len(nodes) > 1 {
				label = node.Provider + "::" + name
			}
			live[label] = node
		}
	}
	return nil
}
