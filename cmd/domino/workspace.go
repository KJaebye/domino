// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
)

const workspaceCommands = "language nodes select catch mode doctor status test scan traffic connections rules providers list add switch update remove rename set-url refresh logs log shell start tun stop restart uninstall help clear exit"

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

func workspaceInput(label string) (string, error) {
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
		i, key, e := a.panel(title, labels, 0, func(int) []panelAction { return nil })
		if e != nil || key == "" {
			return nil, e
		}
		if i >= 0 && key == "test" && len(items[i].args) == 5 && items[i].args[0] == "select" {
			return []string{"test", "--node", items[i].args[4]}, nil
		}
		if i >= 0 && key == "select" {
			return items[i].args, nil
		}
	}
}

func (a *app) workspaceMenu(cmd string) ([]string, error) {
	switch cmd {
	case "list":
		return nil, a.configPanel()
	case "scan":
		return a.menu(cmd, itemFor(a.tr("Scan all profiles", "扫描全部配置"), cmd), itemFor(a.tr("Enter a file path", "指定配置文件路径"), cmd, "--source"))
	case "catch":
		return a.menu(cmd, itemFor(a.tr("Choose a profile", "选择外部配置"), cmd, "--choose"), itemFor(a.tr("Capture all profiles", "捕获全部配置"), cmd, "all"))
	case "traffic":
		return a.menu(cmd, itemFor(a.tr("Toggle inline traffic", "开关内嵌流量监控"), cmd, "--inline"), itemFor(a.tr("Full screen", "全屏监控"), cmd, "--full"))
	case "connections":
		return a.menu(cmd, itemFor(a.tr("Active connections", "查看活跃连接"), cmd), itemFor(a.tr("Close one connection", "选择关闭一个连接"), cmd, "--choose"), itemFor(a.tr("Close all connections", "关闭全部连接"), cmd, "--all"))
	case "rules":
		return a.menu(cmd, itemFor(a.tr("Runtime rules", "运行规则"), cmd, "--limit", "20"), itemFor(a.tr("Custom rules", "自定义规则"), cmd, "--custom"), itemFor(a.tr("Search", "搜索规则"), cmd, "--search"), itemFor(a.tr("Add", "新增规则"), cmd, "add"), itemFor(a.tr("Remove", "删除规则"), cmd, "remove"))
	case "providers":
		return a.menu(cmd, itemFor(a.tr("Proxy providers", "节点集合"), cmd, "--kind", "proxy"), itemFor(a.tr("Rule providers", "规则集合"), cmd, "--kind", "rule"))
	case "uninstall":
		return a.menu(cmd, itemFor(a.tr("Preview changes", "预览清理范围"), cmd, "--dry-run"), itemFor(a.tr("Uninstall and delete profiles after confirmation", "确认后卸载并删除配置"), cmd, "--confirm"))
	case "test":
		return a.testPicker()
	}
	var choices []string
	switch cmd {
	case "mode":
		choices = []string{"rule", "global", "direct"}
	case "shell", "tun", "proxy":
		choices = []string{"status", "on", "off"}
	case "language":
		choices = []string{"zh", "en"}
	case "log":
		choices = []string{"debug", "info", "warning", "error", "silent"}
	case "switch", "rename", "remove", "update", "set-url":
		s, e := a.subscriptions()
		if e != nil {
			return nil, e
		}
		for _, item := range s.items {
			choices = append(choices, item.text("name"))
		}
		if cmd == "update" {
			choices = append(choices, "all")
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
		var items []menuItem
		for _, choice := range choices {
			prefix := "  "
			if choice == current {
				prefix = "● "
			}
			items = append(items, itemFor(prefix+choice, cmd, "--set", choice))
		}
		return a.menu(cmd, items...)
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
	choices := []menuItem{itemFor(a.tr("All profiles · summary", "全部配置 · 汇总"), "test", "--all")}
	for _, item := range s.items {
		name := item.text("name")
		choices = append(choices, itemFor(name, "test", "--config", name))
	}
	choices = append(choices, itemFor(a.tr("Current profile · group", "当前配置 · 策略组"), "test", "--group"), itemFor(a.tr("Current profile · node", "当前配置 · 节点"), "test", "--node"))
	return a.menu(a.tr("Latency", "延迟测试"), choices...)
}
