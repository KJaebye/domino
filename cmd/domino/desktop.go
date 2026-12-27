// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

func saveJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return save(path, data)
}
func (a *app) proxyCommand(args []string) error {
	action, service := "status", ""
	machine, batch := false, false
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		args = args[1:]
	}
	for len(args) > 0 {
		switch args[0] {
		case "--service", "--set":
			if len(args) < 2 {
				return errUsage
			}
			if args[0] == "--set" {
				action = args[1]
			} else {
				service = args[1]
			}
			args = args[1:]
		case "--json":
			machine = true
		case "--batch":
			batch = true
		default:
			return errUsage
		}
		args = args[1:]
	}
	run := func() error { return a.desktop(action, service, machine, batch, true) }
	switch action {
	case "on", "off":
		return a.locked(run)
	case "status":
		return run()
	}
	return errUsage
}

type endpoint struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server"`
	Port    int    `json:"port"`
	Auth    bool   `json:"authenticated"`
}

func (e endpoint) owned(port int) bool {
	return e.Enabled && e.Port == port && (e.Server == "127.0.0.1" || e.Server == "localhost" || e.Server == "::1")
}

var kinds = []string{"web", "secureweb", "socksfirewall"}

type endpoints map[string]endpoint
type backupProxy struct {
	Service string          `json:"service"`
	Proxies endpoints       `json:"proxies"`
	Port    int             `json:"domino_port"`
	Pending json.RawMessage `json:"pending,omitempty"`
}

const networksetup = "/usr/sbin/networksetup"

func networkService(service string) (string, error) {
	raw, ok := query(networksetup, "-listallnetworkservices")
	if !ok {
		return "", errors.New("cannot list network services")
	}
	if service == "" {
		route, _ := query("/sbin/route", "-n", "get", "default")
		device := regexp.MustCompile(`interface:\s*(\S+)`).FindStringSubmatch(route)
		if len(device) == 2 {
			order, _ := query(networksetup, "-listnetworkserviceorder")
			current := ""
			pattern := regexp.MustCompile(`^\(\d+\) (.+)`)
			for _, line := range strings.Split(order, "\n") {
				if m := pattern.FindStringSubmatch(line); m != nil {
					current = m[1]
				}
				if strings.Contains(line, "Device: "+device[1]+")") {
					service = current
					break
				}
			}
		}
	}
	for _, line := range strings.Split(raw, "\n")[1:] {
		if service != "" && service == line && !strings.HasPrefix(line, "*") {
			return service, nil
		}
	}
	return "", errors.New("specify an active network service with --service")
}
func readEndpoints(service string) (endpoints, error) {
	result := endpoints{}
	for _, kind := range kinds {
		raw, ok := query(networksetup, "-get"+kind+"proxy", service)
		fields := map[string]string{}
		for _, line := range strings.Split(raw, "\n") {
			key, value, found := strings.Cut(line, ": ")
			if found {
				fields[key] = value
			}
		}
		if !ok || fields["Enabled"] == "" {
			return nil, errors.New("cannot read network service proxy")
		}
		port, _ := strconv.Atoi(fields["Port"])
		auth := fields["Authenticated Proxy Enabled"]
		result[kind] = endpoint{fields["Enabled"] == "Yes", fields["Server"], port, auth == "1" || auth == "Yes"}
	}
	return result, nil
}
func setEndpoint(service, kind string, value endpoint, batch bool) error {
	run := func(args ...string) error {
		if text, ok := query(networksetup, args...); ok && !strings.HasPrefix(text, "** Error") {
			return nil
		}
		return systemCommand(true, batch, networksetup, args...)
	}
	if value.Server != "" && value.Port > 0 {
		if err := run("-set"+kind+"proxy", service, value.Server, strconv.Itoa(value.Port), "off"); err != nil {
			return err
		}
	}
	state := "off"
	if value.Enabled {
		state = "on"
	}
	return run("-set"+kind+"proxystate", service, state)
}
func (a *app) desktop(action, service string, machine, batch, render bool) error {
	var cfg struct {
		Port      int `json:"mixed-port"`
		Proxies   []json.RawMessage
		Providers map[string]json.RawMessage `json:"proxy-providers"`
	}
	if err := read(filepath.Join(a.data, "config.json"), &cfg); err != nil && action == "on" {
		return err
	}
	if action == "on" {
		if cfg.Port < 1024 || cfg.Port > 65535 {
			return errors.New("invalid proxy port")
		}
		var manifest struct {
			Pending bool `json:"awaiting_subscription"`
		}
		read(filepath.Join(filepath.Dir(a.data), "manifest.json"), &manifest)
		if manifest.Pending && len(cfg.Proxies)+len(cfg.Providers) == 0 {
			return errors.New("select a profile first")
		}
		if active, _ := a.service().state(); !active {
			return errors.New("start Domino first")
		}
		if err := a.ready(); err != nil {
			return err
		}
	}
	if runtime.GOOS == "linux" {
		return a.gnome(action, cfg.Port, machine, render)
	}
	path := filepath.Join(a.prefs, "system-proxy.json")
	if err := noLinks(a.prefs, path); err != nil {
		return err
	}
	var record backupProxy
	err := read(path, &record)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if service == "" {
		service = record.Service
	}
	if action == "off" && record.Service == "" && !render {
		return nil
	}
	service, err = networkService(service)
	if err != nil {
		return err
	}
	current, err := readEndpoints(service)
	if err != nil {
		return err
	}
	if action != "status" {
		if len(record.Pending) > 0 || record.Service != "" && record.Service != service {
			return errors.New("network service has an outstanding restore operation")
		}
		targets, baseline := endpoints{}, endpoints{}
		if action == "on" {
			pac, ok := query(networksetup, "-getautoproxyurl", service)
			auto, found := query(networksetup, "-getproxyautodiscovery", service)
			if !ok || !found || strings.Contains(pac, "Enabled: Yes") || strings.Contains(auto, ": On") {
				return errors.New("cannot replace automatic proxy configuration")
			}
		}
		for _, kind := range kinds {
			value := current[kind]
			baseline[kind] = value
			if value.owned(record.Port) && record.Port > 0 {
				baseline[kind] = record.Proxies[kind]
			}
			if action == "on" {
				if value.Auth {
					return errors.New("authenticated proxy cannot be backed up")
				}
				targets[kind] = endpoint{true, "127.0.0.1", cfg.Port, false}
			} else if value.owned(record.Port) && record.Port > 0 {
				targets[kind] = baseline[kind]
			} else if value.owned(cfg.Port) {
				value.Enabled = false
				targets[kind] = value
			}
		}
		if action == "on" {
			if err = saveJSON(path, backupProxy{Service: service, Port: cfg.Port, Proxies: baseline}); err != nil {
				return err
			}
		}
		var changed []string
		for _, kind := range kinds {
			target, ok := targets[kind]
			if !ok || target == current[kind] {
				continue
			}
			changed = append(changed, kind)
			if err = setEndpoint(service, kind, target, batch); err != nil {
				break
			}
		}
		var after endpoints
		if err == nil {
			after, err = readEndpoints(service)
			if err == nil {
				for k, want := range targets {
					if after[k] != want && (want.Enabled || want.Server != "" && want.Port != 0 || after[k].Enabled) {
						err = errors.New("system proxy readback mismatch")
						break
					}
				}
			}
		}
		if err != nil {
			for _, k := range changed {
				if e := setEndpoint(service, k, current[k], batch); e != nil {
					return fmt.Errorf("proxy recovery incomplete: %w", e)
				}
			}
			if action == "on" && record.Service != "" {
				if e := saveJSON(path, record); e != nil {
					return e
				}
			}
			return err
		}
		current = after
		if action == "off" {
			if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			record = backupProxy{}
		} else {
			record.Port = cfg.Port
			record.Service = service
		}
	}
	if !render {
		return nil
	}
	available := false
	for _, v := range current {
		if record.Service == service && v.owned(record.Port) {
			available = true
		}
	}
	if machine {
		return output(object{"service": service, "proxies": current, "restore_available": available})
	}
	fmt.Println(clean(service))
	for _, kind := range kinds {
		value := current[kind]
		if value.Enabled {
			fmt.Printf("  %s  %s:%d\n", kind, clean(value.Server), value.Port)
		} else {
			fmt.Println(" ", kind, a.tr("Off", "关闭"))
		}
	}
	return nil
}
