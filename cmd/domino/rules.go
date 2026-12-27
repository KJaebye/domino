// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (a *app) customRules() ([]string, error) {
	path := filepath.Join(a.prefs, "rules.json")
	if err := noLinks(a.prefs, path); err != nil {
		return nil, err
	}
	var saved struct {
		Schema  int
		Prepend []string
	}
	if err := read(path, &saved); os.IsNotExist(err) {
		return []string{}, nil
	} else if err != nil {
		return nil, err
	}
	if saved.Schema != 1 || saved.Prepend == nil {
		return nil, errors.New("invalid custom rule file")
	}
	return saved.Prepend, nil
}

func combineRules(first, base []string) []string {
	merged := []string{}
	seen := map[string]bool{}
	for _, v := range first {
		if !seen[v] {
			merged = append(merged, v)
			seen[v] = true
		}
	}
	for _, v := range base {
		if !seen[v] {
			merged = append(merged, v)
		}
	}
	return merged
}

func (a *app) ruleCommand(args []string) error {
	custom, machine := false, false
	var rest []string
	for _, v := range args {
		switch v {
		case "--custom":
			custom = true
		case "--json":
			machine = true
		default:
			rest = append(rest, v)
		}
	}
	if len(rest) > 0 && (rest[0] == "add" || rest[0] == "remove") {
		if custom || len(rest) != 2 {
			return errUsage
		}
		rule := strings.TrimSpace(rest[1])
		if !strings.Contains(rule, ",") || len([]rune(rule)) > 8192 || clean(rule) != rule {
			return errors.New("invalid Mihomo rule")
		}
		return a.locked(func() error { return a.changeRule(rest[0], rule, machine) })
	}
	if !custom {
		return a.manage("rules", args)
	}
	opts, err := parse("rules", rest)
	if err != nil {
		return err
	}
	limit := 50
	if opts["limit"] != "" {
		limit, _ = strconv.Atoi(opts["limit"])
	}
	if limit < 1 || limit > 100000 {
		return errUsage
	}
	rules, err := a.customRules()
	if err != nil {
		return err
	}
	matches := []string{}
	for _, rule := range rules {
		if strings.Contains(strings.ToLower(rule), strings.ToLower(opts["match"])) {
			matches = append(matches, rule)
		}
	}
	total := len(matches)
	if total > limit {
		matches = matches[:limit]
	}
	if machine {
		return output(object{"source": "custom", "rules": matches, "total": total})
	}
	humanHeader(a.tr("Custom rules", "自定义规则"), fmt.Sprintf(a.tr("%d rules  ·  matched from top to bottom", "%d 条  ·  从上到下匹配"), total), "32")
	if len(matches) == 0 {
		fmt.Println(a.tr("  No custom rules.", "  没有自定义规则。"))
	}
	for _, v := range matches {
		fmt.Println("  " + clean(v))
	}
	return nil
}
func (a *app) changeRule(action, rule string, machine bool) error {
	prior, err := a.customRules()
	if err != nil {
		return err
	}
	updated := []string{}
	if action == "add" {
		updated = append(updated, rule)
	}
	found := false
	for _, v := range prior {
		if v == rule {
			found = true
		} else {
			updated = append(updated, v)
		}
	}
	if action == "remove" && !found {
		return errors.New("custom rule not found")
	}
	if action == "add" && found {
		if machine {
			return output(object{"changed": false, "rule": rule, "message": a.tr("Rule already exists", "该自定义规则已存在。")})
		}
		fmt.Println(a.tr("Rule already exists", "该自定义规则已存在。"))
		return nil
	}
	path := filepath.Join(a.data, "config.json")
	basePath := filepath.Join(a.data, "rules-base.json")
	var config record
	if err = read(path, &config); err != nil {
		return err
	}
	if config == nil {
		return errors.New("missing configuration")
	}
	var base []string
	if err = read(basePath, &base); os.IsNotExist(err) {
		if config["rules"] != nil {
			if err = json.Unmarshal(config["rules"], &base); err != nil {
				return err
			}
		} else {
			base = []string{}
		}
	} else if err != nil {
		return err
	}
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	var live record
	if err = c.request("GET", "/configs", nil, &live); err != nil {
		return err
	}
	for _, key := range []string{"mode", "log-level"} {
		if live[key] != nil {
			config[key] = live[key]
		}
	}
	config["rules"], _ = json.Marshal(combineRules(updated, base))
	picks, err := c.selections()
	if err != nil {
		return err
	}
	files := changes{}
	if err = files.put(path, config); err != nil {
		return err
	}
	if err = files.put(basePath, base); err != nil {
		return err
	}
	if err = files.put(filepath.Join(a.prefs, "rules.json"), object{"schema": 1, "prepend": updated}); err != nil {
		return err
	}
	backup, err := a.commitConfig("rules", c, files, picks, picks)
	if err != nil {
		return err
	}
	if machine {
		return output(object{"changed": true, "action": action, "rule": rule, "backup": backup, "mode": config.text("mode")})
	}
	fmt.Println(action, rule)
	return nil
}
