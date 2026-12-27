// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	"golang.org/x/term"
	"os"

	"strings"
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
