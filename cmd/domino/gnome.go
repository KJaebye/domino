// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type desktopRecord struct {
	Schema   int               `json:"schema"`
	Backend  string            `json:"backend"`
	Original map[string]string `json:"original"`
	Applied  map[string]string `json:"applied"`
	Restore  object            `json:"restore,omitempty"`
}

func gsettings(action, key string, value ...string) (string, error) {
	schema := "org.gnome.system.proxy"
	switch key {
	case "same":
		key = "use-same-proxy"
	case "auth":
		schema += ".http"
		key = "use-authentication"
	default:
		if kind, attr, ok := strings.Cut(key, "."); ok {
			schema += "." + kind
			key = attr
		}
	}
	text, ok := query("gsettings", append([]string{action, schema, key}, value...)...)
	if !ok {
		return "", errors.New("GNOME proxy settings unavailable")
	}
	return strings.TrimSpace(text), nil
}
func (a *app) gnome(action string, port int, machine, render bool) error {
	path := filepath.Join(a.prefs, "linux-system-proxy.json")
	if err := noLinks(a.prefs, path); err != nil {
		return err
	}
	var prev desktopRecord
	err := read(path, &prev)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if prev.Restore != nil {
		return errors.New("unfinished GNOME proxy transaction")
	}
	if !strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "gnome") {
		if _, ok := query("pgrep", "-u", strconv.Itoa(os.Getuid()), "-x", "gnome-shell"); !ok {
			if !render && prev.Applied == nil {
				return nil
			}
			return errors.New("GNOME desktop unavailable")
		}
	}
	keys := []string{"same", "http.host", "http.port", "https.host", "https.port", "socks.host", "socks.port", "mode"}
	current, original, target := map[string]string{}, map[string]string{}, map[string]string{}
	for _, key := range append(keys, "auth", "ftp.host", "ftp.port") {
		value, err := gsettings("get", key)
		if err != nil {
			return err
		}
		current[key], original[key], target[key] = value, value, value
		if prev.Applied != nil && prev.Applied[key] == value {
			original[key] = prev.Original[key]
		}
	}
	if action == "on" {
		if current["auth"] == "true" || current["mode"] == "'auto'" {
			return errors.New("automatic or authenticated proxy in use")
		}
		target["mode"], target["same"] = "'manual'", "false"
		for _, k := range []string{"http", "https", "socks"} {
			target[k+".host"], target[k+".port"] = "'127.0.0.1'", strconv.Itoa(port)
		}
	} else if action == "off" && prev.Applied != nil {
		target = original
		for _, k := range []string{"http", "https", "socks"} {
			h, p := k+".host", k+".port"
			if current[h] != prev.Applied[h] || current[p] != prev.Applied[p] {
				target[h], target[p], target["mode"], target["same"] = current[h], current[p], current["mode"], current["same"]
			}
		}
	}
	if action != "status" {
		if action == "on" {
			next := desktopRecord{Schema: 1, Backend: "gnome", Original: original, Applied: target}
			if err := saveJSON(path, next); err != nil {
				return err
			}
		}
		var changed []string
		for _, key := range keys {
			if current[key] == target[key] {
				continue
			}
			changed = append(changed, key)
			_, err := gsettings("set", key, target[key])
			got, readErr := gsettings("get", key)
			if err != nil || readErr != nil || got != target[key] {
				for i := len(changed) - 1; i >= 0; i-- {
					k := changed[i]
					if _, err = gsettings("set", k, current[k]); err != nil {
						return errors.New("GNOME proxy recovery incomplete")
					}
				}
				if prev.Applied != nil {
					if err = saveJSON(path, prev); err != nil {
						return err
					}
				}
				return errors.New("GNOME proxy change failed")
			}
		}
		if action == "off" {
			if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		current = target
	}
	if !render {
		return nil
	}
	if machine {
		return output(object{"backend": "gnome", "mode": strings.Trim(current["mode"], "'"), "settings": current})
	}
	fmt.Println("GNOME", clean(current["mode"]))
	for _, kind := range []string{"http", "https", "socks"} {
		fmt.Printf("%s %s:%s\n", kind, clean(current[kind+".host"]), clean(current[kind+".port"]))
	}
	return nil
}

func gnomeSummary(port int) object {
	result := object{"routing": "unavailable", "ports": []int{}}
	if !strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "gnome") && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return result
	}
	mode, err := gsettings("get", "mode")
	if err != nil {
		return result
	}
	switch mode {
	case "'none'":
		result["routing"] = "off"
	case "'auto'":
		result["routing"] = "pac"
	case "'manual'":
		ports := []int{}
		matched, enabled := 0, 0
		for _, kind := range []string{"http", "https", "socks"} {
			h, e := gsettings("get", kind+".host")
			if e != nil {
				return result
			}
			if h == "''" {
				continue
			}
			value, e := gsettings("get", kind+".port")
			if e != nil {
				return result
			}
			n, _ := strconv.Atoi(value)
			enabled++
			if n == port && (h == "'localhost'" || h == "'127.0.0.1'" || h == "'::1'") {
				matched++
			}
			ports = append(ports, n)
		}
		result["ports"] = ports
		switch {
		case matched == 0:
			result["routing"] = "other"
		case matched == enabled:
			result["routing"] = "domino"
		default:
			result["routing"] = "mixed"
		}
	}
	return result
}
