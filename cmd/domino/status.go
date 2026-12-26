// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func query(program string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, program, args...).Output()
	return string(b), err == nil
}

func (a *app) proxySummary(port int) object {
	raw, ok := query("/usr/sbin/scutil", "--proxy")
	if !ok {
		return object{"routing": "unknown", "ports": []int{}}
	}
	fields := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		key, value, found := strings.Cut(line, " : ")
		if found {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	if fields["ProxyAutoConfigEnable"] == "1" || fields["ProxyAutoDiscoveryEnable"] == "1" {
		return object{"routing": "pac", "ports": []int{}}
	}
	enabled, matched := 0, 0
	ports := []int{}
	seen := map[int]bool{}
	for _, proto := range []string{"HTTP", "HTTPS", "SOCKS"} {
		if fields[proto+"Enable"] != "1" {
			continue
		}
		enabled++
		n, _ := strconv.Atoi(fields[proto+"Port"])
		if !seen[n] {
			ports = append(ports, n)
			seen[n] = true
		}
		switch strings.ToLower(fields[proto+"Proxy"]) {
		case "localhost", "127.0.0.1", "::1":
			if fields[proto+"Port"] == strconv.Itoa(port) {
				matched++
			}
		}
	}
	sort.Ints(ports)
	routing := "other"
	switch {
	case enabled == 0:
		routing = "off"
	case matched == enabled:
		routing = "domino"
	case matched > 0:
		routing = "mixed"
	}
	return object{"routing": routing, "ports": ports}
}

func probe(port int, target string) (string, bool) {
	if target == "" {
		target = "https://www.cloudflare.com/cdn-cgi/trace"
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || port < 1024 || port > 65535 {
		return "", false
	}
	proxy := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer transport.CloseIdleConnections()
	client := http.Client{Timeout: 25 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(target)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", false
	}
	match := regexp.MustCompile("(?m)^loc=([A-Z]{2})$").FindSubmatch(b)
	if match == nil {
		return "", true
	}
	return string(match[1]), true
}

func (a *app) status() error {
	data, err := a.statusJSON(false)
	if err != nil {
		return err
	}
	fmt.Println("Domino  · ", a.tr("Runtime status", "运行状态"))
	if data["installed"] != true {
		fmt.Println(a.tr("Not installed", "尚未安装运行环境"))
		return nil
	}
	fmt.Println("  CLI", version, " · Mihomo", clean(str(data["version"])))
	if data["cli_mismatch"] == true {
		fmt.Println(a.tr("Installed CLI build differs", "已安装的 CLI 与当前构建不同"), data["runtime_cli_build"])
	}
	service := a.tr("Stopped", "已停止")
	if data["active"] == true {
		service = a.tr("Running", "运行中")
	}
	if data["enabled"] == true {
		service += a.tr(" · Start at login", " · 自动启动")
	}
	fmt.Println(" ", a.tr("Service", "服务"), " ", service)
	port := data["proxy_port"].(int)
	proxy := data["system_proxy"].(object)
	fmt.Println(" ", a.tr("System proxy", "系统代理"), " ", proxy["routing"], proxy["ports"])
	shell := data["shell_proxy"].(object)
	tun := data["tun"].(object)
	fmt.Println(" ", a.tr("Shell policy", "终端策略"), " ", shell["enabled"], " · TUN", tun["enabled"])
	profile := str(data["subscription"])
	if profile == "" {
		profile = a.tr("Standalone", "独立配置")
	}
	fmt.Println(" ", a.tr("Profile", "配置"), " ", clean(profile), " · ", clean(str(data["mode"])))
	if data["awaiting_subscription"] == true {
		fmt.Println(a.tr("Awaiting subscription", "待添加订阅"))
		return nil
	}
	if data["active"] != true {
		return nil
	}
	if data["controller_reachable"] != true {
		return errors.New("Mihomo controller unreachable")
	}
	var manifest struct {
		URL string `json:"test_url"`
	}
	read(filepath.Join(filepath.Dir(a.data), "manifest.json"), &manifest)
	fmt.Println(" ", a.tr("Checking proxy connectivity…", "正在检查代理连通性…"))
	country, healthy := probe(port, manifest.URL)
	if healthy {
		fmt.Println(" ●", a.tr("Proxy connectivity verified", "代理连接正常"), country)
	} else {
		fmt.Println(" ○", a.tr("Connectivity check failed", "连通检查未通过"))
	}
	return nil
}
