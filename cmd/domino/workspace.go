// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const workspaceCommands = "language nodes select catch mode doctor status test scan traffic connections rules providers list add switch upgrade update remove rename set-url refresh logs log shell start tun stop restart uninstall help clear exit"

// A workspace always belongs to the machine running this CLI. Never feed
// slash-command operands back to the SSH destination parser.
func workspaceArgs(line string) ([]string, error) {
	words, _, e := workspaceWords(line, false)
	if e != nil {
		return nil, errUsage
	}
	if len(words) == 0 {
		return nil, nil
	}
	cmd := strings.TrimLeft(words[0], "/")
	switch cmd {
	case "quit", "q":
		cmd = "exit"
	case "":
		cmd = "help"
	case "lang":
		cmd = "language"
	case "delay":
		cmd = "test"
	case "configs":
		words[0] = cmd
		if len(words) == 1 {
			cmd = "list"
		} else {
			switch words[1] {
			case "list", "add", "switch", "update", "remove", "rename", "set-url":
				words = words[1:]
				cmd = words[0]
			default:
				if strings.HasPrefix(words[1], "--") {
					return words, nil
				}
				return nil, errUsage
			}
		}
	}
	if strings.Contains(cmd, " ") || cmd != "proxy" && !strings.Contains(" "+workspaceCommands+" ", " "+cmd+" ") {
		return nil, errUsage
	}
	words[0] = cmd
	args := words[1:]
	if len(args) == 0 {
		if cmd == "logs" {
			return []string{"logs", "--lines", "30"}, nil
		}
		return words, nil
	}
	first := args[0]
	switch cmd {
	case "exit", "clear", "help", "refresh", "status", "logs", "start", "stop", "restart":
		return nil, errUsage
	case "mode", "log", "shell", "tun", "proxy":
		if len(args) == 2 && first == "--set" && cmd != "shell" && cmd != "tun" {
			args = args[1:]
		}
		if len(args) != 1 {
			return nil, errUsage
		}
		allowed := "on off status"
		if cmd == "mode" {
			allowed = "rule global direct"
		}
		if cmd == "log" {
			allowed = "debug info warning error silent"
		}
		if !strings.Contains(" "+allowed+" ", " "+args[0]+" ") || strings.Contains(args[0], " ") {
			return nil, errUsage
		}
		if cmd == "mode" || cmd == "log" {
			return []string{cmd, "--set", args[0]}, nil
		}
		return []string{cmd, args[0]}, nil
	case "nodes":
		if !strings.HasPrefix(first, "-") {
			return []string{cmd, "--group", strings.Join(args, " ")}, nil
		}
	case "doctor":
		if len(args) == 1 && !strings.HasPrefix(first, "-") {
			return []string{cmd, "--url", first}, nil
		}
	case "providers":
		if len(args) == 1 && (first == "proxy" || first == "rule") {
			return []string{cmd, "--kind", first}, nil
		}
	case "rules":
		if first == "--list" && len(args) == 1 {
			return []string{cmd, "--limit", "20"}, nil
		}
		if first != "add" && first != "remove" && !strings.HasPrefix(first, "-") {
			return []string{cmd, "--limit", "20", "--match", strings.Join(args, " ")}, nil
		}
	case "scan", "connections":
		if len(args) == 1 && (cmd == "scan" && first == "--all" || cmd == "connections" && first == "--list") {
			return []string{cmd}, nil
		}
	case "uninstall":
		if len(args) != 1 || first != "--confirm" && first != "--dry-run" {
			return nil, errUsage
		}
	}
	return words, nil
}

func (a *app) workspaceInput(label string) (string, error) {
	if v := a.view; v != nil {
		v.question = label
		defer func() { v.question = ""; v.previous = nil }()
		value, e := v.readLine()
		if e == io.EOF {
			e = errWorkspaceExit
		}
		return strings.TrimSpace(value), e
	}
	fmt.Print(label, " › ")
	value, e := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(value), e
}

type menuItem struct {
	label string
	args  []string
}

func itemFor(label string, args ...string) menuItem { return menuItem{label, args} }

func (a *app) menu(title string, items ...menuItem) ([]string, error) {
	if len(items) == 0 {
		return nil, errors.New(a.tr("No matching entries", "没有可选项"))
	}
	labels := make([]string, len(items))
	for i, item := range items {
		labels[i] = item.label
	}
	for {
		i, key, e := a.panel(title, labels, 0, func(int) []panelAction { return nil }, items...)
		if e != nil || key == "" {
			return nil, e
		}
		if i >= 0 && key == "select" {
			return items[i].args, nil
		}
	}
}

func (a *app) workspaceMenu(cmd string) ([]string, error) {
	switch cmd {
	case "upgrade":
		return a.menu(a.tr("Upgrade components", "独立更新"),
			itemFor(a.tr("Check Domino version", "检查 Domino 版本"), cmd, "check"),
			itemFor(a.tr("Upgrade Domino CLI", "升级 Domino 管理程序"), cmd),
			itemFor(a.tr("Upgrade Mihomo core", "升级 Mihomo 内核"), cmd, "mihomo"),
			itemFor(a.tr("Update Geo databases", "更新 Geo 数据库"), cmd, "geo"))
	case "list":
		return nil, a.configPanel()
	case "language":
		return a.menu(a.tr("Interface language", "界面语言"),
			itemFor("English (en)", cmd, "en"),
			itemFor("简体中文 (zh)", cmd, "zh"))
	case "catch":
		return a.menu(a.tr("Capture external profiles", "捕获外部配置"),
			itemFor(a.tr("Select an external profile", "选择一个外部配置"), cmd, "--choose"),
			itemFor(a.tr("All profiles · duplicates skipped automatically", "全部配置 · 重复项自动跳过"), cmd, "all"))
	case "scan":
		return a.menu(a.tr("Scan profiles", "扫描配置"),
			itemFor(a.tr("Scan all external and Domino profiles", "扫描全部外部配置与 Domino 配置"), cmd),
			itemFor(a.tr("Specify profile file path", "指定配置文件路径"), cmd, "--source"))
	case "traffic":
		toggle := a.tr("Open inline live dashboard", "打开内嵌动态面板")
		if a.view != nil && a.view.inline {
			toggle = a.tr("Close inline dashboard", "关闭内嵌面板")
		}
		return a.menu(a.tr("Live traffic dashboard", "动态流量面板"),
			itemFor(toggle, cmd, "--inline"),
			itemFor(a.tr("Open full-screen dashboard · q returns", "打开独立全屏面板 · q 返回"), cmd, "--full"))
	case "connections":
		return a.menu(a.tr("Connection management", "连接管理"),
			itemFor(a.tr("Show active connections", "查看活跃连接"), cmd),
			itemFor(a.tr("Choose a connection to close", "选择关闭一个连接"), cmd, "--choose"),
			itemFor(a.tr("Close all active connections", "关闭全部活跃连接"), cmd, "--all"))
	case "rules":
		return a.menu(a.tr("Routing rules", "分流规则"),
			itemFor(a.tr("Show runtime rules", "查看运行规则"), cmd, "--limit", "20"),
			itemFor(a.tr("Show custom rules", "查看自定义规则"), cmd, "--custom"),
			itemFor(a.tr("Search runtime rules", "搜索运行规则"), cmd, "--search"),
			itemFor(a.tr("Add a custom rule", "添加自定义规则"), cmd, "add"),
			itemFor(a.tr("Choose a custom rule to remove", "选择删除自定义规则"), cmd, "remove"))
	case "providers":
		return a.menu(a.tr("Select provider type", "选择集合类型"),
			itemFor(a.tr("Node providers · proxy", "节点集合 · proxy"), cmd, "--kind", "proxy"),
			itemFor(a.tr("Rule providers · rule", "规则集合 · rule"), cmd, "--kind", "rule"))
	case "shell":
		return a.menu(a.tr("Terminal proxy", "终端代理"),
			itemFor(a.tr("on · Use Domino in the terminal", "on · 在终端中使用 Domino 代理"), cmd, "on"),
			itemFor(a.tr("off · Restore previous proxy settings", "off · 恢复原代理设置"), cmd, "off"),
			itemFor(a.tr("status · Show port and environment variables", "status · 查看端口和环境变量"), cmd, "status"))
	case "tun":
		return a.menu("TUN",
			itemFor("on · TUN", cmd, "on"),
			itemFor("off · TUN", cmd, "off"),
			itemFor("status · TUN", cmd, "status"))
	case "proxy":
		return a.menu(a.tr("System proxy", "系统代理"),
			itemFor(a.tr("Enable Domino system proxy", "开启 Domino 系统代理"), cmd, "on"),
			itemFor(a.tr("Restore previous system proxy settings", "恢复此前的系统代理设置"), cmd, "off"))
	case "uninstall":
		return a.menu(a.tr("Uninstall Domino", "卸载 Domino"),
			itemFor(a.tr("Preview cleanup without changes", "预览清理范围（不修改）"), cmd, "--dry-run"),
			itemFor(a.tr("Uninstall runtime, profiles and backups (confirmation required)", "卸载运行环境并删除配置、备份（需确认）"), cmd, "--confirm"))
	case "test":
		return a.testPicker()
	}
	var choices []string
	switch cmd {
	case "mode":
		choices = []string{"rule", "global", "direct"}
	case "log":
		choices = []string{"debug", "info", "warning", "error", "silent"}
	case "switch", "rename", "remove", "update", "set-url":
		s, e := a.subscriptions()
		if e != nil {
			return nil, e
		}
		var updates []menuItem
		for _, item := range s.items {
			name := item.text("name")
			if cmd == "update" {
				if item.text("kind") == "subscription" {
					updates = append(updates, itemFor(name, profileUpdate(name)...))
				}
				continue
			}
			if cmd == "remove" && item.text("id") == s.active {
				continue
			}
			choices = append(choices, name)
		}
		if cmd == "update" {
			if len(updates) > 0 {
				updates = append(updates, itemFor(a.tr("Update all subscriptions", "更新全部订阅"), "update", "all"))
			}
			return a.menu(a.tr("Update profile", "更新配置"), updates...)
		}
	default:
		return []string{cmd}, nil
	}
	if len(choices) == 0 {
		return nil, errors.New(a.tr("No profiles", "暂无配置"))
	}
	if cmd == "log" || cmd == "mode" {
		key := cmd
		if key == "log" {
			key = "log-level"
		}
		current := ""
		if c, err := a.connect(); err == nil {
			var cfg object
			if c.request("GET", "/configs", nil, &cfg) == nil {
				current = str(cfg[key])
			}
			c.client.CloseIdleConnections()
		}
		labels := map[string]string{"rule": a.tr("Rule mode    Select outbound by routing rules", "规则模式  按分流规则选择出口"), "global": a.tr("Global mode  Use the current GLOBAL selection", "全局模式  使用 GLOBAL 当前选择"), "direct": a.tr("Direct mode  Connect directly to destinations", "直连模式  直接连接目标"), "debug": a.tr("Debug    debug", "调试  debug"), "info": a.tr("Info     info", "信息  info"), "warning": a.tr("Warning  warning", "警告  warning"), "error": a.tr("Error    error", "错误  error"), "silent": a.tr("Silent   silent", "静默  silent")}
		var items []menuItem
		for _, choice := range choices {
			prefix := "  "
			if choice == current {
				prefix = "● "
			}
			items = append(items, itemFor(prefix+labels[choice], cmd, "--set", choice))
		}
		title := a.tr("Select proxy mode", "选择运行模式")
		if cmd == "log" {
			title = a.tr("Log level", "日志级别")
		}
		return a.menu(title, items...)
	}
	choice, e := a.pick(cmd, choices)
	if e != nil || choice == "" {
		return nil, e
	}

	if cmd == "remove" && confirm(a.tr("Remove ", "删除 ")+clean(choice)+"?", options{}) != nil {
		return nil, nil
	}
	return []string{cmd, choice}, nil
}

func (a *app) testPicker() ([]string, error) {
	s, e := a.subscriptions()
	if e != nil {
		return nil, e
	}
	choices := []menuItem{itemFor(a.tr("All profiles · summarize available/unavailable nodes", "全部配置 · 汇总可用/不可用节点"), "test", "--all")}
	for _, item := range s.items {
		name := item.text("name")
		choices = append(choices, itemFor(name, "test", "--config", name))
	}
	choices = append(choices, itemFor(a.tr("Active profile · select a group to test", "当前配置 · 选择策略组检测"), "test", "--group"), itemFor(a.tr("Active profile · select a node to test", "当前配置 · 选择单个节点检测"), "test", "--node"))
	return a.menu(a.tr("Test profile nodes · select a profile", "检测配置节点 · 选择配置"), choices...)
}
