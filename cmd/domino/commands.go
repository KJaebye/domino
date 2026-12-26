// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	"golang.org/x/term"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func arguments(args []string, boolean, values string) (options, []string, error) {
	opts := options{}
	var positional []string
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		if !strings.HasPrefix(word, "-") {
			positional = append(positional, word)
			continue
		}
		if !strings.HasPrefix(word, "--") {
			return nil, nil, errUsage
		}
		key, value, assigned := strings.Cut(word[2:], "=")
		if key == "" || strings.ContainsAny(key, " \t\n") {
			return nil, nil, errUsage
		}
		if strings.Contains(" "+boolean+" ", " "+key+" ") {
			if assigned {
				return nil, nil, errUsage
			}
			opts[key] = "yes"
			continue
		}
		if !strings.Contains(" "+values+" ", " "+key+" ") {
			return nil, nil, errUsage
		}
		if !assigned {
			if len(args) == 0 || strings.HasPrefix(args[0], "--") {
				return nil, nil, errUsage
			}
			value = args[0]
			args = args[1:]
		}
		if value == "" {
			return nil, nil, errUsage
		}
		if key == "resource-dir" || key == "exclude" {
			if prior := opts[key]; prior != "" {
				value = prior + "\n" + value
			}
		}
		opts[key] = value
	}
	return opts, positional, nil
}
func (opts options) number(key string, dflt int) int {
	if opts[key] == "" {
		return dflt
	}
	n, _ := strconv.Atoi(opts[key])
	return n
}
func (a *app) expand(path string) string {
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(a.home, path[2:])
	}
	return path
}
func confirm(prompt string, opts options) error {
	if opts["yes"] != "" {
		return nil
	}
	if !term.IsTerminal(0) {
		return errors.New("confirmation requires --yes")
	}
	fmt.Fprint(os.Stderr, prompt, " [y/N] ")
	var value string
	if _, err := fmt.Fscanln(os.Stdin, &value); err != nil || !strings.EqualFold(value, "y") && !strings.EqualFold(value, "yes") {
		return errors.New("cancelled")
	}
	return nil
}

func isCommand(word string) bool {
	switch word {
	case "lang", "language", "upgrade", "catch", "deploy", "plan", "status", "scan", "doctor", "nodes", "select", "start", "stop", "restart", "logs", "mode", "log", "log-level", "test", "delay", "connections", "traffic", "rules", "providers", "tun", "shell", "ui", "env", "completion", "rollback", "uninstall", "export", "list", "add", "switch", "update", "remove", "rename", "set-url", "configs", "proxy", "init", "install", "call", "capabilities":
		return true
	}
	return false
}
