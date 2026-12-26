// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (a *app) isolated(root string) (*controller, func(), error) {
	work, err := os.MkdirTemp("", "domino-test-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(work) }
	keep := false
	defer func() {
		if !keep {
			cleanup()
		}
	}()
	files := changes{}
	if err = collectFiles(root, work, files); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(work, "config.json")
	cfg, err := document(files[path])
	if err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	address := listener.Addr().String()
	listener.Close()
	secret, err := token()
	if err != nil {
		return nil, nil, err
	}
	cfg["external-controller"], cfg["secret"] = address, secret
	for _, key := range []string{"mixed-port", "port", "socks-port", "redir-port", "tproxy-port", "tun", "listeners", "external-controller-unix", "external-controller-tls"} {
		delete(cfg, key)
	}
	if err = files.put(path, cfg); err != nil {
		return nil, nil, err
	}
	if err = files.write(); err != nil {
		return nil, nil, err
	}
	core := filepath.Join(filepath.Dir(a.data), "mihomo")
	cmd := exec.Command(core, "-d", work, "-f", path)
	if err = cmd.Start(); err != nil {
		return nil, nil, err
	}
	cleanup = func() { cmd.Process.Kill(); cmd.Wait(); os.RemoveAll(work) }
	isolated := &app{data: work}
	if err = isolated.ready(); err != nil {
		return nil, nil, err
	}
	c, err := isolated.connect()
	if err != nil {
		return nil, nil, err
	}
	keep = true
	return c, cleanup, nil
}

func (c *controller) measure(opts options) ([]object, error) {
	var result struct{ Proxies map[string]proxy }
	if err := c.request("GET", "/proxies", nil, &result); err != nil {
		return nil, err
	}
	if err := c.expandProviders(result.Proxies); err != nil {
		return nil, err
	}
	var nodes []string
	query := opts["node"] + opts["group"] + opts["name"]
	if query != "" {
		var matches []string
		for _, name := range names(result.Proxies) {
			if name == query {
				matches = []string{name}
				break
			}
			if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
				matches = append(matches, name)
			}
		}
		if len(matches) != 1 {
			return nil, errors.New("node or group must match exactly one entry")
		}
		item := result.Proxies[matches[0]]
		if opts["group"] != "" && item.All == nil {
			return nil, errors.New("unknown group")
		}
		nodes = matches
		if item.All != nil && opts["node"] == "" {
			nodes = item.All
		}
	} else {
		for _, name := range names(result.Proxies) {
			if result.Proxies[name].All != nil {
				continue
			}
			switch name {
			case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
				continue
			}
			nodes = append(nodes, name)
		}
	}
	timeout := opts.number("timeout", 5000)
	c.client.Timeout = time.Duration(timeout+2000) * time.Millisecond
	params := url.Values{"url": {opts["url"]}, "timeout": {strconv.Itoa(timeout)}}
	rows := make([]object, len(nodes))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				node := nodes[index]
				row := object{"name": node, "ok": false, "delay_ms": nil}
				key, err := segment(node)
				route := result.Proxies[node].delayPath
				if route == "" {
					route = "/proxies/" + key + "/delay"
				}
				var reply struct{ Delay *int }
				if err == nil && c.request("GET", route+"?"+params.Encode(), nil, &reply) == nil && reply.Delay != nil {
					row["ok"], row["delay_ms"] = true, *reply.Delay
				}
				rows[index] = row
			}
		}()
	}
	for i := range nodes {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return rows, nil
}
func (a *app) delay(args []string) error {
	opts, pos, err := arguments(args, "json all", "timeout url config group node")
	if err != nil || len(pos) > 1 {
		return errUsage
	}
	if opts["url"] == "" {
		opts["url"] = "https://www.gstatic.com/generate_204"
	}
	if !validURL(opts["url"]) || opts.number("timeout", 5000) < 100 || opts.number("timeout", 5000) > 60000 {
		return errUsage
	}
	if len(pos) > 0 {
		opts["name"] = pos[0]
	}
	count := 0
	for _, key := range []string{"name", "config", "node", "group", "all"} {
		if opts[key] != "" {
			count++
		}
	}
	if count > 1 {
		return errUsage
	}
	s, err := a.subscriptions()
	if err != nil {
		return err
	}
	summary := count == 0 || opts["all"] != "" || opts["name"] == "all"
	var rows []object
	if summary {
		rows = []object{}
	}
	if opts["name"] != "" && !summary && s.find(opts["name"]) != nil {
		opts["config"] = opts["name"]
		delete(opts, "name")
	}
	if opts["config"] != "" && s.find(opts["config"]) == nil {
		return errors.New("unknown profile")
	}
	if summary || opts["config"] != "" {
		for _, item := range s.items {
			if !summary && item.text("name") != opts["config"] {
				continue
			}
			stat := object{"name": item.text("name"), "active": item.text("id") == s.active, "status": "uncached", "available": nil, "unavailable": nil, "total": item["node_count"]}
			if item.text("revision") == "" {
				if !summary {
					return errors.New("update the profile first")
				}
				rows = append(rows, stat)
				continue
			}
			c, stop, e := a.isolated(s.cache(item))
			var tests []object
			if e == nil {
				tests, e = c.measure(opts)
				c.client.CloseIdleConnections()
				stop()
			}
			if !summary {
				if e != nil {
					return e
				}
				rows = tests
				break
			}
			if e != nil {
				stat["status"] = "failed"
			} else {
				ok := 0
				for _, r := range tests {
					if r["ok"] == true {
						ok++
					}
				}
				stat["status"], stat["total"], stat["available"], stat["unavailable"] = "tested", len(tests), ok, len(tests)-ok
			}
			rows = append(rows, stat)
		}
	} else {
		c, err := a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		rows, err = c.measure(opts)
		if err != nil {
			return err
		}
	}
	if opts["json"] != "" {
		return output(rows)
	}
	for _, row := range rows {
		name := clean(str(row["name"]))
		if summary {
			fmt.Printf("%s  %s  %v / %v\n", name, row["status"], row["available"], row["total"])
		} else if row["ok"] == true {
			fmt.Println(name, row["delay_ms"], "ms")
		} else {
			fmt.Println(name, a.tr("Unavailable", "不可用"))
		}
	}
	return nil
}
