// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"

	"errors"
	"fmt"
	"github.com/mattn/go-shellwords"
	"golang.org/x/term"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func promptSecret(prompt string) (string, error) {
	if !term.IsTerminal(0) {
		return "", errors.New("use --url for noninteractive input")
	}
	fmt.Fprint(os.Stderr, prompt)
	data, err := term.ReadPassword(0)
	fmt.Fprintln(os.Stderr)
	return string(data), err
}

func (a *app) choose(label string, items []string, query string) (string, error) {
	matches := []string{}
	for _, name := range items {
		if query != "" && query == name {
			return name, nil
		}
		if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
			matches = append(matches, name)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		return "", errors.New(a.tr("No matches", "没有匹配项"))
	}
	if !term.IsTerminal(0) {
		return "", errors.New(a.tr("Specify an exact name and --group", "请指定完整名称和 --group"))
	}
	if term.IsTerminal(1) {
		choice, e := a.pick(label, matches)
		if choice == "" && e == nil {
			return "", errors.New(a.tr("Cancelled", "已取消"))
		}
		return choice, e
	}
	return "", errors.New("terminal output required")
}

func (a *app) selectNode(args []string) error {
	var group, node string
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		switch word {
		case "--group", "--node":
			if len(args) == 0 {
				return errUsage
			}
			if word == "--group" {
				group = args[0]
			} else {
				node = args[0]
			}
			args = args[1:]
		default:
			if node != "" || strings.HasPrefix(word, "-") {
				return errUsage
			}
			node = word
		}
	}
	if node == "" && !term.IsTerminal(0) {
		return errUsage
	}
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	var live struct{ Proxies map[string]proxy }
	if err = c.request("GET", "/proxies", nil, &live); err != nil {
		return err
	}
	var cfg struct{ Mode string }
	if err = c.request("GET", "/configs", nil, &cfg); err != nil {
		return err
	}
	groups := []string{}
	for _, name := range names(live.Proxies) {
		item := live.Proxies[name]
		if !selectable(item.Type) || name == "GLOBAL" && cfg.Mode != "global" && group != "GLOBAL" {
			continue
		}
		for _, v := range item.All {
			if strings.Contains(strings.ToLower(v), strings.ToLower(node)) {
				groups = append(groups, name)
				break
			}
		}
	}
	group, err = a.choose(a.tr("Group", "策略组"), groups, group)
	if err != nil {
		return err
	}
	node, err = a.choose(a.tr("Node", "节点"), live.Proxies[group].All, node)
	if err != nil {
		return err
	}
	return a.locked(func() error { return c.nodes(options{"group": group, "node": node}) })
}

func (a *app) ui(target string) error {
	if !term.IsTerminal(0) || !term.IsTerminal(1) {
		return a.help(nil)
	}
	a.banner(target)
	fmt.Println(a.tr("Enter /help for commands, /exit to leave.", "输入 /help 查看命令，/exit 退出。"))
	editor := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}, "domino › ")
	editor.AutoCompleteCallback = func(line string, pos int, key rune) (string, int, bool) {
		if key != '\t' {
			return line, pos, false
		}
		part := strings.TrimPrefix(line[:pos], "/")
		words := strings.Split(part, " ")
		_, matches := a.complete(words)
		if len(matches) != 1 {
			return line, pos, false
		}
		value := matches[0]
		if strings.ContainsAny(value, " \t") {
			value = strconv.Quote(value)
		}
		start := pos - len(words[len(words)-1])
		return line[:start] + value + " " + line[pos:], start + len(value) + 1, true
	}
	for {
		old, err := term.MakeRaw(0)
		if err != nil {
			return err
		}
		line, err := editor.ReadLine()
		if restoreErr := term.Restore(0, old); restoreErr != nil {
			return restoreErr
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		words, err := shellwords.Parse(strings.TrimSpace(line))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			continue
		}
		if len(words) == 0 {
			continue
		}
		words[0] = strings.TrimPrefix(words[0], "/")
		switch words[0] {
		case "exit", "quit", "q":
			return nil
		case "clear":
			fmt.Print("\033[2J\033[H")
			continue
		case "", "help":
			words = append(words[1:], "--help")
		case "ui":
			continue
		case "configs":
			words = words[1:]
			if len(words) == 0 {
				words = []string{"list"}
			}
		}
		if len(words) == 1 && target == "" {
			var choices []string
			switch words[0] {
			case "list":
				if e := a.configPanel(); e != nil {
					fmt.Fprintln(os.Stderr, e)
				}
				continue
			case "mode":
				choices = []string{"rule", "global", "direct"}
			case "shell", "tun", "proxy":
				choices = []string{"status", "on", "off"}
			case "language", "lang":
				choices = []string{"zh", "en"}
			case "log":
				choices = []string{"debug", "info", "warning", "error", "silent"}
			case "switch", "rename", "remove", "update", "set-url":
				s, e := a.subscriptions()
				if e != nil {
					fmt.Fprintln(os.Stderr, e)
					continue
				}
				for _, item := range s.items {
					choices = append(choices, item.text("name"))
				}
				if words[0] == "update" {
					choices = append(choices, "all")
				}
			}
			if len(choices) > 0 {
				choice, e := a.pick(words[0], choices)
				if e != nil {
					return e
				}
				if choice == "" {
					continue
				}
				if words[0] == "mode" {
					words = append(words, "--set")
				}
				if words[0] == "remove" && confirm(a.tr("Remove ", "删除 ")+clean(choice)+"?", options{}) != nil {
					continue
				}
				words = append(words, choice)
				if words[0] == "rename" {
					fmt.Print(a.tr("New name › ", "新名称 › "))
					name, e := bufio.NewReader(os.Stdin).ReadString('\n')
					if e != nil {
						return e
					}
					words = append(words, strings.TrimSpace(name))
				}
			}
		}
		if target != "" {
			words = append([]string{target}, words...)
		}
		if err = a.run(words); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}

func (a *app) banner(target string) {
	width, _, _ := term.GetSize(1)
	if width == 0 {
		width = 100
	}
	logo, _ := assets.ReadFile("assets/logo.txt")
	lines := strings.Split(strings.TrimSpace(string(logo)), "\n")
	if target == "" {
		target = "localhost"
	}
	meta := []string{"Domino  v" + version, target}
	if target == "localhost" {
		state := a.tr("Not initialized", "未初始化")
		var cfg struct {
			Port int `json:"mixed-port"`
			Mode string
		}
		if read(filepath.Join(a.data, "config.json"), &cfg) == nil {
			state = a.tr("Controller offline", "接口离线")
			if c, err := a.connect(); err == nil {
				c.client.Timeout = 400 * time.Millisecond
				var live struct{ Mode string }
				if c.request("GET", "/configs", nil, &live) == nil {
					cfg.Mode = live.Mode
					state = a.tr("Controller online · Exit unchecked", "接口在线 · 出网未检测")
				}
				c.client.CloseIdleConnections()
			}
			meta[1] += "  ·  " + clean(cfg.Mode)
			if s, err := a.subscriptions(); err == nil {
				for _, item := range s.items {
					if item.text("id") == s.active {
						meta[1] += "  ·  " + clean(item.text("name"))
					}
				}
			}
			state += fmt.Sprintf("  ·  :%d", cfg.Port)
		}
		meta = append(meta, "● "+state)
	}
	logoWidth := 0
	for _, line := range lines {
		if len([]rune(line)) > logoWidth {
			logoWidth = len([]rune(line))
		}
	}
	if width > logoWidth+45 {
		offset := (len(lines) - len(meta)) / 2
		for i, line := range lines {
			text := ""
			if i >= offset && i-offset < len(meta) {
				text = meta[i-offset]
			}
			fmt.Printf("  %-*s    %s\n", logoWidth, line, text)
		}
		return
	}
	if width > logoWidth+2 {
		fmt.Print(string(logo))
	}
	for _, line := range meta {
		fmt.Println(" ", line)
	}
}
