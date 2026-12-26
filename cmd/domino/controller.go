// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type controller struct {
	Address string `json:"external-controller"`
	Secret  string `json:"secret"`
	client  *http.Client
	ctx     context.Context
}

func (a *app) connect() (*controller, error) {
	c := &controller{}
	if err := read(filepath.Join(a.data, "config.json"), c); err != nil {
		return nil, err
	}
	match := regexp.MustCompile(`^127\.0\.0\.1:([0-9]{1,5})$`).FindStringSubmatch(c.Address)
	if match == nil {
		return nil, errors.New("invalid local controller address")
	}
	port, _ := strconv.Atoi(match[1])
	if port < 1 || port > 65535 || c.Secret == "" {
		return nil, errors.New("invalid controller configuration")
	}
	c.client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, nil
}

func (c *controller) request(method, route string, payload object, result any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, "http://"+c.Address+route, body)
	if err != nil {
		return errors.New("invalid controller request")
	}
	if c.ctx != nil {
		req = req.WithContext(c.ctx)
	}
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return errors.New("Mihomo controller unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Mihomo HTTP %d", resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 64<<20))
	decoder.UseNumber()
	if err := decoder.Decode(result); err != nil {
		return errors.New("invalid Mihomo response")
	}
	return nil
}

func (a *app) locked(fn func() error) error {
	if a.lockHeld {
		return fn()
	}
	for _, base := range []string{"domino.lock", "robot-clash.lock"} {
		path := filepath.Join(a.home, ".local/share", base)
		flags := os.O_RDWR | syscall.O_NOFOLLOW
		if base == "domino.lock" {
			flags |= os.O_CREATE
		}
		file, err := os.OpenFile(path, flags, 0600)
		if base == "robot-clash.lock" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		defer file.Close()
		if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return errors.New(a.tr("Another modification is running", "另一个操作正在修改配置"))
		}
	}
	if err := a.recoverConfig(); err != nil {
		return err
	}
	a.lockHeld = true
	defer func() { a.lockHeld = false }()
	return fn()
}

func (c *controller) apply(key, value string) error {
	if err := c.request("PATCH", "/configs", object{key: value}, nil); err != nil {
		return err
	}
	var live object
	if err := c.request("GET", "/configs", nil, &live); err != nil {
		return err
	}
	if live[key] != value {
		return errors.New("Mihomo readback mismatch")
	}
	return nil
}

func (a *app) option(c *controller, key, value string, machine bool) error {
	choices := []string{"rule", "global", "direct"}
	if key == "log-level" {
		choices = []string{"debug", "info", "warning", "error", "silent"}
	}
	var live object
	if err := c.request("GET", "/configs", nil, &live); err != nil {
		return err
	}
	current, ok := live[key].(string)
	if !ok {
		return errors.New("missing runtime setting")
	}
	if value == "" {
		if machine {
			return output(object{key: current})
		}
		for _, choice := range choices {
			mark := " "
			if current == choice {
				mark = "●"
			}
			fmt.Println(mark, choice)
		}
		return nil
	}
	valid := false
	for _, choice := range choices {
		if value == choice {
			valid = true
		}
	}
	if !valid {
		return fmt.Errorf("invalid %s", key)
	}
	path := filepath.Join(a.data, "config.json")
	var config map[string]json.RawMessage
	if err := read(path, &config); err != nil {
		return err
	}
	if config == nil {
		return errors.New("empty configuration")
	}
	config[key], _ = json.Marshal(value)
	encoded, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	err = c.apply(key, value)
	if err == nil {
		err = save(path, encoded)
	}
	if err != nil {
		if c.apply(key, current) != nil {
			return errors.New("setting failed and recovery incomplete")
		}
		return fmt.Errorf("setting rolled back: %w", err)
	}
	if machine {
		return output(object{key: value, "persisted": true})
	}
	fmt.Println(key, value)
	return nil
}

func sourceSelections(profile object, origin string, opts options) (map[string]string, error) {
	picks := map[string]string{}
	address, socket := opts["controller"], opts["controller-socket"]
	explicit := address != "" || socket != ""
	if !explicit {
		if opts["subscription"] != "" || opts["skip-live"] != "" || filepath.Base(filepath.Dir(origin)) == "profiles" {
			return picks, nil
		}
		address = str(profile["external-controller"])
		if endpoint := str(profile["external-controller-unix"]); endpoint != "" {
			if info, e := os.Stat(endpoint); e == nil && info.Mode()&os.ModeSocket != 0 {
				socket = endpoint
			}
		}
	}
	if address == "" && socket == "" {
		return picks, nil
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	if socket != "" {
		if !filepath.IsAbs(socket) {
			return nil, errors.New("expected absolute controller socket path")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
		address = "localhost"
	}
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || !(u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1") {
		return nil, errors.New("expected loopback controller")
	}
	if socket == "" && u.Hostname() == "localhost" {
		u.Host = strings.Replace(u.Host, "localhost", "127.0.0.1", 1)
	}
	c := controller{Address: u.Host, Secret: str(profile["secret"]), client: &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	live, e := c.selections()
	if e != nil {
		if explicit {
			return nil, e
		}
		return picks, nil
	}
	if profile["mode"] == "global" && live["GLOBAL"] != "" {
		picks["GLOBAL"] = live["GLOBAL"]
	}
	for _, raw := range sequence(profile["proxy-groups"]) {
		group := mapping(raw)
		name := str(group["name"])
		if !selectable(str(group["type"])) || live[name] == "" {
			continue
		}
		picks[name] = live[name]
		choices := sequence(group["proxies"])
		for i, choice := range choices {
			if choice == live[name] {
				copy(choices[1:i+1], choices[:i])
				choices[0] = choice
				break
			}
		}
	}
	return picks, nil
}
