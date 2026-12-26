// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

type object map[string]any

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

type profile struct {
	ID, Name, Kind, Revision, URL string
	Updated                       *string `json:"updated_at"`
	Nodes                         *int    `json:"node_count"`
	Groups                        *int    `json:"group_count"`
	Checked                       *string `json:"usage_checked_at"`
	UsageError                    *string `json:"usage_error"`
	Usage                         *struct {
		Upload, Download, Total *uint64
		Expire                  uint64
	}
}

func (p profile) summary() object {
	u := p.Usage
	if u == nil || u.Upload == nil || u.Download == nil || u.Total == nil {
		return nil
	}
	used, total := *u.Upload+*u.Download, *u.Total
	result := object{"upload_bytes": *u.Upload, "download_bytes": *u.Download, "used_bytes": used, "total_bytes": total, "remaining_bytes": nil, "percent_used": nil, "status": "unknown", "checked_at": p.Checked, "age_seconds": nil, "freshness": "unknown", "expired": false, "expires_at": nil}
	if used < *u.Upload {
		return nil
	}
	if total > 0 {
		percent := float64(used) * 100 / float64(total)
		status := "normal"
		remaining := uint64(0)
		if used <= total {
			remaining = total - used
		}
		switch {
		case used > total:
			status = "exceeded"
		case percent >= 90:
			status = "critical"
		case percent >= 70:
			status = "warning"
		}
		result["status"], result["percent_used"], result["remaining_bytes"] = status, percent, remaining
	}
	stale := p.UsageError != nil && *p.UsageError == "request_failed"
	if p.Checked != nil {
		if checked, err := time.Parse(time.RFC3339, *p.Checked); err == nil {
			age := int64(time.Since(checked).Seconds())
			if age < 0 {
				age = 0
			}
			result["age_seconds"], result["freshness"] = age, "fresh"
			stale = stale || age >= 21600
		}
	}
	result["stale"] = stale
	if stale {
		result["freshness"] = "stale"
	}
	if u.Expire > 0 && u.Expire <= 253402300799 {
		result["expires_at"] = time.Unix(int64(u.Expire), 0).UTC().Format("2006-01-02T15:04:05-07:00")
		result["expired"] = int64(u.Expire) <= time.Now().Unix()
	}
	return result
}

func (a *app) list(machine bool) error {
	var registry struct{ Items []profile }
	if err := read(filepath.Join(a.prefs, "subscriptions/index.json"), &registry); err != nil && !os.IsNotExist(err) {
		return err
	}
	var marker struct{ ID string }
	if err := read(filepath.Join(a.data, "subscription.json"), &marker); err != nil && !os.IsNotExist(err) {
		return err
	}
	source := a.tr("Not initialized", "尚未初始化")
	if _, err := os.Stat(filepath.Join(a.data, "config.json")); err == nil {
		source = a.tr("Current profile without a linked subscription", "未关联订阅的当前配置")
	}
	var active *string
	rows := []object{}
	for _, p := range registry.Items {
		selected := marker.ID != "" && marker.ID == p.ID
		if selected {
			source = p.Name
			active = &source
		}
		var host any
		if u, err := url.Parse(p.URL); err == nil && u.Hostname() != "" {
			host = strings.ToLower(u.Hostname())
		}
		rows = append(rows, object{"name": p.Name, "kind": p.Kind, "active": selected, "cached": p.Revision != "", "host": host, "updated_at": p.Updated, "node_count": p.Nodes, "group_count": p.Groups, "usage": p.summary(), "usage_checked_at": p.Checked, "usage_error": p.UsageError})
	}
	if machine {
		return output(object{"active": active, "current_source": source, "configs": rows})
	}
	fmt.Printf("Domino  ·  %s\n  %s  %s\n\n", a.tr("Profiles", "配置列表"), a.tr("Current", "当前配置"), clean(source))
	for _, p := range registry.Items {
		mark := " "
		if p.ID != "" && p.ID == marker.ID {
			mark = "●"
		}
		fmt.Printf("  %s %-18s", mark, clean(p.Name))
		if p.Nodes != nil {
			fmt.Printf(" %d %s", *p.Nodes, a.tr("nodes", "节点"))
		}
		if usage := p.summary(); usage != nil {
			fmt.Printf("  %.2f / %.2f GiB", float64(usage["used_bytes"].(uint64))/(1<<30), float64(*p.Usage.Total)/(1<<30))
			if usage["stale"] == true {
				fmt.Print(a.tr(" (cached)", "（缓存）"))
			}
		}
		if p.Checked != nil && p.summary() == nil {
			fmt.Print(a.tr(" Usage unavailable", " 未提供流量"))
		}
		fmt.Println()
	}
	if len(rows) == 0 {
		fmt.Println(a.tr("  domino add \"Name\"", "  domino add \"名称\""))
	}
	return nil
}
