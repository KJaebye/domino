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
	return checkHTTPTimeout(target, port, insecure, 8*time.Second)
}
func checkHTTPTimeout(target string, port int, insecure bool, timeout time.Duration) object {
	transport := &http.Transport{}
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	if port > 0 {
		transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)})
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
	humanHeader(a.tr("Connectivity diagnostics", "连通性诊断"), "", "")
	for i, row := range []object{direct, proxy} {
		label := []string{a.tr("Direct", "直连"), a.tr("Proxy", "代理")}[i]
		if row["reachable"] == true {
			fmt.Println("  "+style(label, "2"), style(fmt.Sprint("HTTP ", row["http_status"]), "32"))
		} else {
			fmt.Println("  "+style(label, "2"), style(str(row["failure_stage"]), "31"))
		}
	}
	if a.verbose || opts["verbose"] != "" {
		fmt.Println("DNS", addresses)
		fmt.Println(clean(fmt.Sprint(routes)))
	}
	return nil
}

func (a *app) sources() []string { paths, _ := a.discover(); return paths }
func (a *app) discover() ([]string, []string) {
	var warnings []string
	warn := func() {
		if len(warnings) == 0 {
			warnings = append(warnings, a.tr("Invalid or ambiguous Clash Verge index", "Clash Verge 配置索引无效或存在歧义"))
		}
	}
	roots := []string{".config/clash", ".config/mihomo", ".config/clash-verge", ".config/io.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/io.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/com.github.clash-verge-rev.clash-verge-rev", "Library/Application Support/ClashX", ".config/Clash Nyanpasu", "Library/Application Support/Clash Nyanpasu"}
	for i, root := range roots {
		roots[i] = filepath.Join(a.home, root)
	}
	config := a.xdg("XDG_CONFIG_HOME", ".config")
	roots = append(roots, filepath.Join(a.xdg("XDG_DATA_HOME", ".local/share"), "io.github.clash-verge-rev.clash-verge-rev"), filepath.Join(config, "clash-verge"), filepath.Join(config, "clash"), filepath.Join(config, "mihomo"))
	seen := map[string]bool{}
	paths := []string{}
	for _, root := range roots {
		for _, sub := range []string{"", "profiles"} {
			if sub == "profiles" && strings.Contains(strings.ToLower(filepath.Base(root)), "verge") {
				index, e := vergeIndex(root)
				if e != nil || sequence(index["items"]) == nil {
					if !os.IsNotExist(e) {
						warn()
					}
					continue
				}
				ids := map[string]bool{}
				for _, raw := range sequence(index["items"]) {
					item := mapping(raw)
					if item == nil {
						warn()
						continue
					}
					if item["type"] != "local" && item["type"] != "remote" {
						continue
					}
					id, name, file := str(item["uid"]), str(item["name"]), str(item["file"])
					path, e := containedPath(filepath.Join(root, sub), file)
					if e != nil || filepath.Base(file) != file || !validName(id) || !validName(name) || strings.Contains(id+name, "://") {
						warn()
						continue
					}
					if info, e := os.Stat(path); e != nil || !info.Mode().IsRegular() {
						warn()
						continue
					}
					if ids[id] {
						warn()
					}
					ids[id] = true
					if !seen[path] {
						paths = append(paths, path)
						seen[path] = true
					}
				}
				continue
			}
			dir := filepath.Join(root, sub)
			if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
				continue
			}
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
	for _, path := range a.clientFiles() {
		if !seen[path] {
			paths = append(paths, path)
			seen[path] = true
		}
	}
	sort.SliceStable(paths, func(i, j int) bool {
		return filepath.Base(filepath.Dir(paths[i])) != "profiles" && filepath.Base(filepath.Dir(paths[j])) == "profiles"
	})
	return paths, warnings
}
func (a *app) savedClient(path string) bool {
	name := filepath.Base(path)
	return v2rayFile(path) || a.clashDir(filepath.Dir(path)) && name != "config.yaml" && name != "config.yml"
}

var errScanUnchecked = errors.New("source health not confirmed")

func (a *app) scan(args []string) error {
	opts, pos, err := arguments(args, "json", "source")
	if err != nil || len(pos) != 0 {
		return errUsage
	}
	paths, warnings := a.discover()
	current := filepath.Join(a.data, "config.json")
	if info, e := os.Lstat(current); e == nil && info.Mode().IsRegular() {
		paths = append([]string{current}, paths...)
	}
	registry, regErr := a.subscriptions()
	var active any
	managed := []object{}
	if regErr == nil {
		for _, item := range registry.items {
			if registry.active == item.text("id") {
				active = item.text("name")
			}
			managed = append(managed, object{"name": item.text("name"), "kind": item.text("kind"), "active": registry.active == item.text("id"), "cached": item.text("revision") != ""})
		}
	}
	if opts["source"] != "" {
		paths = []string{a.expand(opts["source"])}
	}
	rows := []object{}
	endpoints := map[int][]object{}
	for _, path := range paths {
		b, e := readProfile(path)
		if e != nil && opts["source"] != "" && !v2rayFile(path) {
			return e
		}
		profile, e := document(b)
		if e == nil {
			_, e = independent(profile, 17897, "127.0.0.1:19091", "scan")
		}
		row := object{"source": "clash-config", "config": path, "name": filepath.Base(path), "compatible_config_found": e == nil, "proxy": nil, "default": len(rows) == 0, "exit_checked": false, "healthy": false}
		if e != nil {
			row["config_error"] = a.tr("Invalid source", "配置不可用")
			if v2rayFile(path) {
				row["config_error"] = a.tr("Unsupported or unreadable v2rayN profile", "v2rayN 配置无法读取或格式暂不支持")
			}
		}
		if path == current {
			row["name"] = "Domino"
			row["source"] = "domino"
			if active != nil {
				row["current_config"] = active
			}
			row["import_source"] = publicSnapshot(filepath.Join(a.data, "source"))
		}
		if a.savedClient(path) {
			name := filepath.Base(path)
			label := strings.TrimSuffix(name, filepath.Ext(name))
			client := "ClashX / Clash"
			if v2rayFile(path) {
				client = "v2rayN"
				label = a.tr("Node snapshot", "节点快照")
			}
			row["name"] = client + " · " + label
			row["source_kind"] = "profile"
			row["client_current"] = nil
			row["profile_name"] = label
			row["profile_id"] = name
			row["check_note"] = a.tr("Saved profile, port not checked", "保存配置，不检查保存端口。")
		} else if filepath.Base(filepath.Dir(path)) == "profiles" {
			row["source_kind"] = "profile"
			row["check_note"] = a.tr("Saved profile, port not checked", "保存配置，不检查保存端口。")
			row["profile_id"] = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			row["client_current"] = nil
			if meta, err := vergeProfile(path); err == nil {
				row["profile_id"] = meta.id
				row["name"] = meta.name
				row["profile_name"] = meta.name
				if !meta.ambiguous {
					row["client_current"] = meta.active
				}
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
			check := checkHTTPTimeout("https://www.cloudflare.com/cdn-cgi/trace", n, false, 5*time.Second)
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
	single := opts["source"] != "" && !a.machine
	if opts["json"] == "" {
		humanHeader(a.tr("Profile scan", "配置扫描"), "", "")
		external := len(rows)
		for _, row := range rows {
			if row["source"] == "domino" {
				external--
			}
			fmt.Println(clean(str(row["name"])), clean(str(row["config"])), a.tr("Compatible", "兼容"), row["compatible_config_found"], a.tr("Healthy", "可用"), row["healthy"])
			if row["check_note"] != nil {
				fmt.Println(row["check_note"])
			}
		}
		for _, w := range warnings {
			fmt.Println(w)
		}
		if !single {
			fmt.Printf(a.tr("External profiles: %d · Domino-managed: %d\n", "外部配置 %d · Domino 管理 %d\n"), external, len(managed))
			if regErr == nil && len(managed) > 0 {
				return a.list(false)
			}
		}
	} else if single {
		if e := output(rows[0]); e != nil {
			return e
		}
	} else {
		result := object{"sources": rows}
		if len(warnings) > 0 {
			result["warnings"] = warnings
		}
		if regErr != nil {
			result["managed_configs"] = object{"configs": []object{}, "active": nil, "error": a.tr("Invalid profile registry", "配置库读取失败")}
		} else if _, e := os.Lstat(registry.index); e == nil {
			result["managed_configs"] = object{"active": active, "configs": managed}
		}
		return output(result)
	}
	if single && rows[0]["healthy"] != true {
		return errScanUnchecked
	}
	return nil
}

func publicSnapshot(root string) object {
	result := object{"status": "unknown", "snapshot_path": filepath.Join(root, "config.json")}
	meta, e := verifySource(root)
	if e != nil {
		result["status"] = "invalid"
		return result
	}
	if meta == nil {
		return result
	}
	result["status"] = "known"
	for key, out := range map[string]string{"capture_kind": "capture_kind", "origin_label": "label", "captured_at": "captured_at", "parsed_digest": "import_content_sha256", "snapshot_digest": "snapshot_sha256", "profile_name": "profile_name", "association": "association"} {
		if val := meta.text(key); val != "" && !strings.Contains(val, "://") {
			result[out] = clean(val)
		}
	}
	return result
}

type vergeInfo struct {
	id, name, kind, root string
	active, ambiguous    bool
}

func vergeIndex(root string) (object, error) {
	index := filepath.Join(root, "profiles.yaml")
	if e := noLinks(root, index); e != nil {
		return nil, e
	}
	info, e := os.Stat(index)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > 2<<20 {
		return nil, os.ErrInvalid
	}
	b, e := os.ReadFile(index)
	if e != nil {
		return nil, e
	}
	return document(b)
}
func vergeProfile(path string) (vergeInfo, error) {
	root := filepath.Dir(path)
	kind := "verge-runtime"
	if filepath.Base(root) == "profiles" {
		root = filepath.Dir(root)
		kind = "verge-profile"
	} else if filepath.Base(path) != "clash-verge.yaml" {
		return vergeInfo{}, os.ErrNotExist
	}
	index, e := vergeIndex(root)
	if e != nil {
		return vergeInfo{}, e
	}
	var info vergeInfo
	counts := map[string]int{}
	for _, v := range sequence(index["items"]) {
		item := mapping(v)
		id := str(item["uid"])
		if !validName(id) || strings.Contains(id, "://") {
			continue
		}
		counts[id]++
		active := id == index["current"]
		if kind == "verge-profile" && item["file"] != filepath.Base(path) || kind == "verge-runtime" && !active {
			continue
		}
		if info.id != "" {
			return vergeInfo{}, os.ErrInvalid
		}
		name := str(item["name"])
		if !validName(name) || strings.Contains(name, "://") {
			name = id
		}
		info = vergeInfo{id: id, name: name, kind: kind, root: root, active: active}
	}
	if info.id == "" {
		return vergeInfo{}, os.ErrNotExist
	}
	info.ambiguous = counts[info.id] > 1
	return info, nil
}
