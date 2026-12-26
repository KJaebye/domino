// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"net"
	"strings"
)

func localTarget(host string) bool {
	switch strings.ToLower(strings.TrimRight(host, ".")) {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return host == ""
}

func targetAddress(host string) bool {
	return localTarget(host) || strings.Contains(host, "@") || net.ParseIP(strings.Trim(host, "[]")) != nil
}

// 1.x also accepted a trailing target after positional operands. Never
// reinterpret a single test, select or profile name as a host.
func trailingTarget(args []string) (string, []string) {
	if len(args) < 2 {
		return "", args
	}
	pos := 1
	switch args[0] {
	case "status", "nodes", "doctor", "start", "stop", "restart", "logs", "mode", "connections", "traffic", "providers", "list", "ui", "env", "rollback", "uninstall", "capabilities":
	case "configs":
		switch args[1] {
		case "list", "add", "switch", "update", "remove", "rename", "set-url":
			host, rest := trailingTarget(args[1:])
			return host, append(args[:1:1], rest...)
		}
		return "", args
	case "rules":
		if args[1] == "add" || args[1] == "remove" {
			return "", args
		}
	case "shell", "proxy":
		switch args[1] {
		case "on", "off", "status":
			pos++
		default:
			if !targetAddress(args[1]) {
				return "", args
			}
		}
	case "test", "delay", "add", "switch", "remove", "update", "set-url", "call":
		pos++
	case "rename":
		pos += 2
	case "select":
		if !targetAddress(args[1]) {
			return "", args
		}
		group, node := false, false
		for _, word := range args[2:] {
			key, _, _ := strings.Cut(word, "=")
			group = group || key == "--group"
			node = node || key == "--node"
		}
		if !group || !node {
			return "", args
		}
	default:
		return "", args
	}
	if pos >= len(args) || args[pos] == "" || strings.HasPrefix(args[pos], "-") {
		return "", args
	}
	for _, word := range args[1:pos] {
		if strings.HasPrefix(word, "-") {
			return "", args
		}
	}
	return args[pos], append(args[:pos:pos], args[pos+1:]...)
}
