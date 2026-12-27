// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

type argument struct {
	Value   bool
	Kind    string
	Choices []string
}
type grammar struct {
	Flags       map[string]argument
	Positionals [][]string
	Commands    map[string]*grammar
}

func syntax() *grammar {
	data, _ := assets.ReadFile("assets/commands.json")
	var g grammar
	if err := json.Unmarshal(data, &g); err != nil {
		panic(err)
	}
	return &g
}
func (a *app) help(args []string) error {
	if len(args) == 0 {
		return printAsset("help." + a.tr("en", "zh"))
	}
	data, err := assets.ReadFile("assets/usage." + a.tr("en", "zh") + ".json")
	if err != nil {
		return err
	}
	var usage map[string]string
	if err = json.Unmarshal(data, &usage); err != nil {
		return err
	}
	for len(args) > 0 {
		if message, ok := usage[strings.Join(args, " ")]; ok {
			printUsage(message)
			return nil
		}
		args = args[:len(args)-1]
	}
	return errUsage
}

type entry struct {
	Name string `yaml:"name"`
}

func (a *app) candidates(kind string) []string {
	var items []entry
	if kind == "config" {
		var registry struct{ Items []entry }
		read(filepath.Join(a.prefs, "subscriptions/index.json"), &registry)
		items = registry.Items
	} else {
		var cfg struct {
			Groups    []entry `json:"proxy-groups"`
			Proxies   []entry
			Providers map[string]struct {
				Payload []entry
				Path    string
			} `json:"proxy-providers"`
		}
		read(filepath.Join(a.data, "config.json"), &cfg)
		items = cfg.Groups
		if kind == "node" {
			items = append(items, cfg.Proxies...)
			base, baseErr := filepath.EvalSymlinks(a.data)
			for _, provider := range cfg.Providers {
				items = append(items, provider.Payload...)
				if provider.Path == "" || baseErr != nil {
					continue
				}
				path := provider.Path
				if !filepath.IsAbs(path) {
					path = filepath.Join(a.data, path)
				}
				path, err := filepath.EvalSymlinks(path)
				if err != nil || !strings.HasPrefix(path, base+string(os.PathSeparator)) {
					continue
				}
				info, err := os.Stat(path)
				if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
					continue
				}
				b, err := os.ReadFile(path)
				var cache struct {
					Proxies []entry `yaml:"proxies"`
				}
				if err == nil && yaml.Unmarshal(b, &cache) == nil {
					items = append(items, cache.Proxies...)
				}
			}
		}
	}
	result := []string{}
	for _, item := range items {
		result = append(result, item.Name)
	}
	return result
}
func (a *app) complete(words []string) (string, []string) {
	if len(words) == 0 {
		words = []string{""}
	}
	prefix, previous := words[len(words)-1], words[:len(words)-1]
	g := syntax()
	remote := len(previous) > 0 && g.Commands[previous[0]] == nil && !strings.HasPrefix(previous[0], "-")
	if remote {
		previous = previous[1:]
	}
	var pending argument
	command := ""
	count := 0
	for _, word := range previous {
		switch {
		case pending.Value:
			pending = argument{}
		case strings.HasPrefix(word, "-"):
			pending = g.Flags[word]
		case count == 0 && g.Commands[word] != nil:
			g = g.Commands[word]
			command = word
		default:
			count++
		}
	}
	var choices []string
	switch {
	case pending.Value:
		if pending.Kind == "files" {
			return "files", nil
		}
		choices = pending.Choices
		if !remote && (pending.Kind == "group" || pending.Kind == "node" || pending.Kind == "config") {
			choices = append(choices, a.candidates(pending.Kind)...)
		}
	case strings.HasPrefix(prefix, "-"):
		choices = names(g.Flags)
	case len(g.Commands) > 0:
		choices = names(g.Commands)
	default:
		if command == "upgrade" && count == 1 && previous[len(previous)-1] != "auto" {
			return "values", nil
		}
		if count < len(g.Positionals) {
			choices = g.Positionals[count]
		}
		if count == 0 {
			if !remote {
				switch command {
				case "switch", "update", "remove", "rename", "set-url", "test":
					choices = append(choices, a.candidates("config")...)
				}
				if command == "select" || command == "test" {
					choices = append(choices, a.candidates("node")...)
				}
			}
			if command == "update" || command == "test" {
				choices = append(choices, "all")
			}
			if command == "rules" {
				choices = append(choices, "add", "remove")
			}
		}
	}
	sort.Strings(choices)
	result := []string{}
	for _, v := range choices {
		if v == "" || !strings.HasPrefix(v, prefix) || len(result) > 0 && result[len(result)-1] == v {
			continue
		}
		if strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			result = append(result, v)
		}
	}
	return "values", result
}
