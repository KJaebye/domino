// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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

func (a *app) systemProxy(port int) string {
	raw, ok := query("/usr/sbin/scutil", "--proxy")
	if !ok {
		return a.tr("Unknown", "未知")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		key, value, found := strings.Cut(line, " : ")
		if found {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	if fields["ProxyAutoConfigEnable"] == "1" || fields["ProxyAutoDiscoveryEnable"] == "1" {
		return "PAC"
	}
	enabled, matched := 0, 0
	for _, proto := range []string{"HTTP", "HTTPS", "SOCKS"} {
		if fields[proto+"Enable"] != "1" {
			continue
		}
		enabled++
		switch strings.ToLower(fields[proto+"Proxy"]) {
		case "localhost", "127.0.0.1", "::1":
			if fields[proto+"Port"] == strconv.Itoa(port) {
				matched++
			}
		}
	}
	switch {
	case enabled == 0:
		return a.tr("Off", "关闭")
	case matched == enabled:
		return fmt.Sprintf("Domino 127.0.0.1:%d", port)
	case matched > 0:
		return a.tr("Mixed", "部分接入")
	default:
		return a.tr("Other proxy", "其他代理")
	}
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
	// Other service managers continue to use their existing status collectors.
	if runtime.GOOS != "darwin" || filepath.Base(filepath.Dir(a.data)) != "domino" {
		return legacy
	}
	root := filepath.Dir(a.data)
	var tun, shell struct{ Enabled bool }
	var config struct {
		Port int `json:"mixed-port"`
		Mode string
	}
	var manifest struct {
		URL     string `json:"test_url"`
		Pending bool   `json:"awaiting_subscription"`
	}
	if read(filepath.Join(root, "tun-policy.json"), &tun) != nil || tun.Enabled ||
		read(filepath.Join(root, "shell-policy.json"), &shell) != nil ||
		read(filepath.Join(root, "manifest.json"), &manifest) != nil || manifest.Pending ||
		read(filepath.Join(a.data, "config.json"), &config) != nil {
		return legacy
	}
	var marker struct{ ID string }
	var registry struct{ Items []struct{ ID, Name string } }
	profile := a.tr("Standalone", "独立配置")
	if read(filepath.Join(a.data, "subscription.json"), &marker) == nil && read(filepath.Join(a.prefs, "subscriptions/index.json"), &registry) == nil {
		for _, p := range registry.Items {
			if p.ID == marker.ID {
				profile = clean(p.Name)
				break
			}
		}
	}
	const label = "local.domino.mihomo"
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	state, ok := query("/bin/launchctl", "print", domain+"/"+label)
	active := ok && strings.Contains(state, "state = running")
	disabled, ok := query("/bin/launchctl", "print-disabled", domain)
	if !ok {
		return legacy
	}
	_, err := os.Stat(filepath.Join(a.home, "Library/LaunchAgents", label+".plist"))
	auto := err == nil && !regexp.MustCompile(`"local\.domino\.mihomo"\s*=>\s*true`).MatchString(disabled)
	service := a.tr("Stopped", "已停止")
	if active {
		service = a.tr("Running", "运行中")
	}
	if auto {
		service += a.tr(" · Start at login", " · 登录时启动")
	}
	fmt.Println("Domino  · ", a.tr("Runtime status", "运行状态"))
	fmt.Println(" ", a.tr("Service", "服务"), " ", service)
	fmt.Println(" ", a.tr("System proxy", "系统代理"), " ", a.systemProxy(config.Port))
	policy := a.tr("Manual", "手动")
	if shell.Enabled {
		policy = a.tr("Auto", "自动")
	}
	fmt.Println(" ", a.tr("Shell policy", "终端策略"), " ", policy, " · TUN", a.tr("Off", "关闭"))
	if active {
		c, err := a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		var live struct{ Mode string }
		if err = c.request("GET", "/configs", nil, &live); err != nil {
			return err
		}
		config.Mode = live.Mode
	}
	fmt.Println(" ", a.tr("Profile", "配置"), " ", profile, " · ", clean(config.Mode))
	if active {
		fmt.Println(" ", a.tr("Checking proxy connectivity…", "正在检查代理连通性…"))
		country, healthy := probe(config.Port, manifest.URL)
		if healthy {
			fmt.Println(" ●", a.tr("Proxy connectivity verified", "代理连接正常"), country)
		} else {
			fmt.Println(" ○", a.tr("Connectivity check failed", "连通检查未通过"))
		}
	}
	return nil
}
