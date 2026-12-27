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
	title := a.tr("Runtime status", "运行状态")
	if data["installed"] != true {
		humanHeader(title, a.tr("○ Runtime not installed", "○ 尚未安装运行环境"), "33")
		fmt.Println(a.tr("  Next: run the installer.", "  下一步：运行安装程序。"))
		return nil
	}
	service, tone := a.tr("○ Stopped", "○ 已停止"), "33"
	if data["active"] == true {
		service, tone = a.tr("● Running", "● 运行中"), "32"
	}
	if data["enabled"] == true {
		service += a.tr(" · Start at login", " · 自动启动")
	}
	humanHeader(title, service, tone)
	if data["cli_mismatch"] == true {
		fmt.Println("  " + style(a.tr("Installed CLI build differs", "已安装的 CLI 与当前构建不同"), "33"))
	}
	port := data["proxy_port"].(int)
	proxy := data["system_proxy"].(object)
	shell := data["shell_proxy"].(object)
	tun := data["tun"].(object)
	profile := str(data["subscription"])
	if profile == "" {
		profile = a.tr("Standalone", "独立配置")
	}
	flag := func(v any) string {
		if v == true {
			return a.tr("Enabled", "已开启")
		}
		return a.tr("Disabled", "已关闭")
	}
	routing := str(proxy["routing"])
	if routing == "domino" {
		routing = fmt.Sprintf("Domino · 127.0.0.1:%d", port)
	} else if routing == "off" {
		routing = a.tr("Off", "未开启")
	} else if len(fmt.Sprint(proxy["ports"])) > 2 {
		routing += fmt.Sprint(" ", proxy["ports"])
	}
	rows := [][2]string{
		{a.tr("Current profile", "当前配置"), profile},
		{a.tr("Mode", "模式"), str(data["mode"])},
		{a.tr("System proxy", "系统代理"), routing},
		{a.tr("Terminal proxy", "终端代理"), flag(shell["enabled"])},
		{"TUN", flag(tun["enabled"])},
		{"Domino", "v" + version + "  ·  Mihomo " + str(data["version"])},
	}
	if a.verbose || data["cli_mismatch"] == true {
		runtimeCLI, _ := data["runtime_cli_build"].(object)
		rows = append(rows, [2]string{a.tr("Runtime CLI", "运行环境 CLI"), str(runtimeCLI["version"]) + "  " + str(runtimeCLI["fingerprint"])})
	}
	humanRows(rows...)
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
	fmt.Println("\n  " + style(a.tr("Checking proxy connectivity…", "正在检查代理连通性…"), "2"))
	country, healthy := probe(port, manifest.URL)
	if healthy {
		fmt.Println("  "+style("● "+a.tr("Proxy connectivity verified", "代理连接正常"), "32"), country)
	} else {
		fmt.Println("  " + style("○ "+a.tr("Connectivity check failed", "连通检查未通过"), "31"))
	}
	return nil
}
