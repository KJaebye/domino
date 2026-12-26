// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func checkHTTP(target string, port int, insecure bool) object {
	transport := &http.Transport{}
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	if port > 0 {
		transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)})
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(target)
	result := object{"reachable": err == nil, "ok": false, "http_status": nil, "failure_stage": nil}
	if err != nil {
		stage := "connect"
		var dns *net.DNSError
		var certificate x509.UnknownAuthorityError
		switch {
		case errors.As(err, &dns):
			stage = "dns"
		case errors.As(err, &certificate):
			stage = "tls"
		case os.IsTimeout(err):
			stage = "timeout"
		}
		result["failure_stage"] = stage
		return result
	}
	defer response.Body.Close()
	result["http_status"] = response.StatusCode
	result["ok"] = response.StatusCode < 400
	if response.StatusCode >= 400 {
		result["failure_stage"] = "http"
	}
	return result
}

func (a *app) doctor(args []string) error {
	opts, pos, err := arguments(args, "json insecure verbose", "url")
	if err != nil || len(pos) != 0 {
		return errUsage
	}
	target := opts["url"]
	if target == "" {
		target = "https://www.cloudflare.com/cdn-cgi/trace"
	}
	u, err := url.Parse(target)
	if err != nil || !validURL(target) || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("use an HTTPS URL without credentials or query parameters")
	}
	var cfg struct {
		Port int `json:"mixed-port"`
		DNS  map[string]any
	}
	err = read(filepath.Join(a.data, "config.json"), &cfg)
	installed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	insecure := opts["insecure"] != ""
	native, proxied := make(chan object, 1), make(chan object, 1)
	go func() { native <- checkHTTP(target, 0, insecure) }()
	if cfg.Port > 0 {
		go func() { proxied <- checkHTTP(target, cfg.Port, insecure) }()
	} else {
		proxied <- object{"reachable": false, "failure_stage": "not_installed"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	addresses, _ := net.DefaultResolver.LookupHost(ctx, u.Hostname())
	sort.Strings(addresses)
	routes := map[string]string{}
	for _, ip := range addresses {
		if net.ParseIP(ip) == nil {
			continue
		}
		if runtime.GOOS == "darwin" {
			raw, _ := query("/sbin/route", "-n", "get", ip)
			for _, line := range strings.Split(raw, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "interface:") {
					routes[ip] = strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
				}
			}
		} else {
			raw, _ := query("ip", "route", "get", ip)
			routes[ip] = strings.TrimSpace(raw)
		}
	}
	direct, proxy := <-native, <-proxied
	result := object{"platform": runtime.GOOS, "installed": installed, "url": target, "checked_at": time.Now().Format(time.RFC3339), "native": direct, "configured_proxy": proxy, "certificate_verified": !insecure, "system_addresses": addresses, "routes": routes, "dns": object{"enabled": cfg.DNS["enable"], "system_hosts_enabled": cfg.DNS["use-system-hosts"]}}
	if opts["json"] != "" {
		return output(result)
	}
	for i, row := range []object{direct, proxy} {
		label := []string{a.tr("Direct", "直连"), a.tr("Proxy", "代理")}[i]
		if row["reachable"] == true {
			fmt.Println(label, "HTTP", row["http_status"])
		} else {
			fmt.Println(label, row["failure_stage"])
		}
	}
	if a.verbose || opts["verbose"] != "" {
		fmt.Println("DNS", addresses)
		fmt.Println(clean(fmt.Sprint(routes)))
	}
	return nil
}

func (a *app) sources() []string {
	roots := []string{".config/clash", ".config/mihomo", ".config/clash-verge", ".config/io.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/io.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/com.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/ClashX", ".config/Clash Nyanpasu", "Library/Application Support/Clash Nyanpasu"}
	seen := map[string]bool{}
	paths := []string{}
	for _, root := range roots {
		for _, sub := range []string{"", "profiles"} {
			dir := filepath.Join(a.home, root, sub)
			entries, _ := os.ReadDir(dir)
			for _, item := range entries {
				if !item.Type().IsRegular() {
					continue
				}
				name := item.Name()
				if sub == "" && name != "config.yaml" && name != "config.yml" && name != "clash-verge.yaml" && name != "config.json" {
					continue
				}
				switch strings.ToLower(filepath.Ext(name)) {
				case ".yaml", ".yml", ".json":
				default:
					continue
				}
				path := filepath.Join(dir, name)
				if !seen[path] {
					paths = append(paths, path)
					seen[path] = true
				}
			}
		}
	}
	return paths
}

func (a *app) scan(args []string) error {
	opts, pos, err := arguments(args, "json", "source")
	if err != nil || len(pos) != 0 {
		return errUsage
	}
	paths := a.sources()
	if opts["source"] != "" {
		paths = []string{a.expand(opts["source"])}
	}
	rows := []object{}
	endpoints := map[int][]object{}
	for _, path := range paths {
		b, e := os.ReadFile(path)
		if e != nil && opts["source"] != "" {
			return e
		}
		profile, e := document(b)
		if e == nil {
			_, e = independent(profile, 17897, "127.0.0.1:19091", "scan")
		}
		row := object{"source": "clash-config", "config": path, "name": filepath.Base(path), "compatible_config_found": e == nil, "proxy": nil, "default": len(rows) == 0, "exit_checked": false, "healthy": false}
		if e != nil {
			row["config_error"] = a.tr("Invalid source", "配置不可用")
		}
		if filepath.Base(filepath.Dir(path)) == "profiles" {
			row["source_kind"] = "profile"
			row["profile_id"] = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			row["client_current"] = nil
			if meta, err := vergeProfile(path); err == nil {
				row["name"] = meta.name
				row["profile_name"] = meta.name
				row["client_current"] = meta.active
			}
		} else if e == nil {
			for _, k := range []string{"mixed-port", "port"} {
				n, _ := strconv.Atoi(fmt.Sprint(profile[k]))
				if n > 0 && n <= 65535 {
					row["proxy"] = fmt.Sprintf("http://127.0.0.1:%d", n)
					endpoints[n] = append(endpoints[n], row)
					break
				}
			}
		}
		rows = append(rows, row)
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for port, group := range endpoints {
		wg.Add(1)
		go func(n int, items []object) {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			check := checkHTTP("https://www.cloudflare.com/cdn-cgi/trace", n, false)
			for _, row := range items {
				row["exit_checked"] = true
				row["healthy"] = check["ok"]
				if check["ok"] != true {
					row["check_error"] = "proxy check failed"
				}
			}
		}(port, group)
	}
	wg.Wait()
	if opts["source"] != "" && !a.machine {
		if opts["json"] != "" {
			return output(rows[0])
		}
	}
	if opts["json"] == "" {
		for _, row := range rows {
			fmt.Println(clean(str(row["config"])), a.tr("Compatible", "兼容"), row["compatible_config_found"], a.tr("Healthy", "可用"), row["healthy"])
		}
		return a.list(false)
	}
	s, err := a.subscriptions()
	if err != nil {
		return err
	}
	managed := []object{}
	var active any
	for _, item := range s.items {
		if s.active == item.text("id") {
			active = item.text("name")
		}
		managed = append(managed, object{"name": item.text("name"), "kind": item.text("kind"), "active": s.active == item.text("id"), "cached": item.text("revision") != ""})
	}
	return output(object{"sources": rows, "managed_configs": object{"active": active, "configs": managed}})
}

type vergeInfo struct {
	name   string
	active bool
}

func vergeProfile(path string) (vergeInfo, error) {
	if filepath.Base(filepath.Dir(path)) != "profiles" {
		return vergeInfo{}, os.ErrNotExist
	}
	b, e := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), "profiles.yaml"))
	if e != nil {
		return vergeInfo{}, e
	}
	index, e := document(b)
	if e != nil {
		return vergeInfo{}, e
	}
	for _, v := range sequence(index["items"]) {
		item := mapping(v)
		if item["file"] != filepath.Base(path) || !validName(str(item["name"])) {
			continue
		}
		info := vergeInfo{name: str(item["name"]), active: item["uid"] != nil && index["current"] == item["uid"]}

		return info, nil
	}
	return vergeInfo{}, os.ErrNotExist
}
