// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
)

const (
	delayConfigWorkers = 3
	delayNodeWorkers   = 32
)

type delayRun struct {
	ctx      context.Context
	limit    chan struct{}
	progress *delayProgress
}

func newDelayRun(ctx context.Context) *delayRun {
	return &delayRun{ctx: ctx, limit: make(chan struct{}, delayNodeWorkers)}
}

// Preserve the registry order, even if later profiles finish first.
func parallelDelay(ctx context.Context, total, workers int, run func(int)) error {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < total && i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				run(index)
			}
		}()
	}
dispatch:
	for i := 0; i < total; i++ {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()
	return ctx.Err()
}

func delayTargets(live map[string]proxy, opts options) ([]string, error) {
	var nodes []string
	query := opts["node"] + opts["group"] + opts["name"]
	for _, name := range names(live) {
		p := live[name]
		if query != "" {
			if opts["group"] != "" && p.All == nil {
				continue
			}
			if name == query {
				nodes = []string{name}
				break
			}
			if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
				nodes = append(nodes, name)
			}
			continue
		}
		if p.All != nil {
			continue
		}
		switch name {
		case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
			continue
		}
		switch strings.ToLower(p.Type) {
		case "direct", "reject", "rejectdrop", "pass", "passrule", "compatible":
			continue
		}
		nodes = append(nodes, name)
	}
	if query != "" {
		if len(nodes) == 0 {
			return nil, errors.New("unknown node or group")
		}
		if len(nodes) > 1 {
			return nil, fmt.Errorf("ambiguous node or group: %s", clean(strings.Join(nodes, ", ")))
		}
		p := live[nodes[0]]
		if p.All != nil && opts["node"] == "" {
			nodes = nil
			for _, name := range p.All {
				if _, ok := live[name]; ok {
					nodes = append(nodes, name)
					continue
				}
				before := len(nodes)
				for _, label := range names(live) {
					if live[label].Name == name {
						nodes = append(nodes, label)
					}
				}
				if len(nodes) == before {
					nodes = append(nodes, name)
				}
			}
		}
	}
	if len(nodes) == 0 {
		return nil, errors.New("no nodes available for testing")
	}
	return nodes, nil
}

func (r *delayRun) measure(c *controller, opts options) ([]object, error) {
	var result struct{ Proxies map[string]proxy }
	c.ctx = r.ctx
	if e := c.request("GET", "/proxies", nil, &result); e != nil {
		return nil, e
	}
	if e := c.expandProviders(result.Proxies); e != nil {
		return nil, e
	}
	nodes, e := delayTargets(result.Proxies, opts)
	if e != nil {
		return nil, e
	}
	timeout := opts.number("timeout", 5000)
	c.client.Timeout = time.Duration(timeout+2000) * time.Millisecond
	params := url.Values{"url": {opts["url"]}, "timeout": {strconv.Itoa(timeout)}}.Encode()
	rows := make([]object, len(nodes))
	r.progress.update(len(nodes), 0, 0, 0)
	e = parallelDelay(r.ctx, len(nodes), cap(r.limit), func(index int) {
		select {
		case r.limit <- struct{}{}:
		case <-r.ctx.Done():
			return
		}
		defer func() { <-r.limit }()
		node := nodes[index]
		row := object{"name": node, "ok": false, "delay_ms": nil}
		key, err := segment(node)
		route := result.Proxies[node].delayPath
		if route == "" {
			route = "/proxies/" + key + "/delay"
		}
		var reply struct{ Delay *int }
		ok := 0
		if err == nil && c.request("GET", route+"?"+params, nil, &reply) == nil && reply.Delay != nil {
			row["ok"], row["delay_ms"] = true, *reply.Delay
			ok = 1
		}
		rows[index] = row
		r.progress.update(0, 1, ok, 0)
	})
	return rows, e
}

func (a *app) delaySummary(r *delayRun, s *subscriptions, measure func(record) ([]object, error)) ([]object, error) {
	rows := make([]object, len(s.items))
	err := parallelDelay(r.ctx, len(s.items), delayConfigWorkers, func(i int) {
		item := s.items[i]
		stat := object{"name": item.text("name"), "active": item.text("id") == s.active, "total": item["node_count"], "available": nil, "unavailable": nil}
		if item.text("revision") == "" {
			stat["status"] = "uncached"
			stat["message"] = a.tr("Not cached. Update or capture first.", "未缓存，请先更新或捕获配置。")
		} else if results, e := measure(item); e != nil {
			stat["status"] = "error"
			stat["error_code"] = "CONFIG_DELAY_FAILED"
			stat["message"] = a.tr("Could not load or test profile. Check the cache and core.", "配置加载或测速失败，请检查缓存和内核。")
		} else {
			ok := 0
			for _, v := range results {
				if v["ok"] == true {
					ok++
				}
			}
			stat["status"], stat["total"], stat["available"], stat["unavailable"] = "tested", len(results), ok, len(results)-ok
		}
		rows[i] = stat
		r.progress.update(0, 0, 0, 1)
	})
	return rows, err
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
	if opts["name"] != "" && !summary && s.find(opts["name"]) != nil {
		opts["config"] = opts["name"]
		delete(opts, "name")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r := newDelayRun(ctx)
	if !a.machine && opts["json"] == "" && term.IsTerminal(1) {
		r.progress = &delayProgress{app: a}
		if summary {
			r.progress.profiles = len(s.items)
		}
		defer r.progress.close()
	}
	test := func(item record) ([]object, error) {
		if item == nil {
			return nil, errors.New("unknown profile")
		}
		if item.text("revision") == "" {
			return nil, errors.New("update the profile first")
		}
		c, stop, e := a.isolated(ctx, s.cache(item))
		if e != nil {
			return nil, e
		}
		defer stop()
		return r.measure(c, opts)
	}
	var rows []object
	switch {
	case summary:
		rows, err = a.delaySummary(r, s, test)
	case opts["config"] != "":
		rows, err = test(s.find(opts["config"]))
	default:
		c, e := a.connect()
		if e != nil {
			return e
		}
		defer c.client.CloseIdleConnections()
		rows, err = r.measure(c, opts)
	}
	if err != nil {
		return err
	}
	if opts["json"] != "" {
		return output(rows)
	}
	r.progress.close()
	a.printDelay(rows, s, summary, opts["config"])
	return nil
}
