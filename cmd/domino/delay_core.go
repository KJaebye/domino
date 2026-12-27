// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var delayAddresses sync.Map

// Keep concurrent disposable cores from selecting the same address in the
// interval between closing the port reservation and binding the controller.
func reserveDelayAddress() (string, func(), error) {
	for i := 0; i < 16; i++ {
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			return "", nil, e
		}
		addr := l.Addr().String()
		_, used := delayAddresses.LoadOrStore(addr, true)
		l.Close()
		if !used {
			return addr, func() { delayAddresses.Delete(addr) }, nil
		}
	}
	return "", nil, errors.New("no available test controller port")
}

func prepareDelayCore(ctx context.Context, root, work, address string) error {
	if e := noLinks(root, filepath.Join(root, "config.json")); e != nil {
		return e
	}
	b, e := os.ReadFile(filepath.Join(root, "config.json"))
	if e != nil {
		return e
	}
	raw, e := document(b)
	if e != nil {
		return e
	}
	secret, e := token()
	if e != nil {
		return e
	}
	raw["mode"] = "rule"
	cfg, e := independent(raw, 0, address, secret)
	if e != nil {
		return e
	}
	cfg["rules"] = []string{"MATCH,DIRECT"}
	for _, key := range []string{"rule-providers", "sub-rules", "geox-url", "mixed-port"} {
		delete(cfg, key)
	}
	providers := mapping(cfg["proxy-providers"])
	for _, data := range providers {
		p := mapping(data)
		if p == nil {
			return errors.New("invalid cached provider")
		}
		if p["type"] == "http" {
			p["type"] = "file"
		}
		switch p["type"] {
		case "file":
			if _, e := localFile(root, str(p["path"])); e != nil {
				return e
			}
		case "inline":
		default:
			return errors.New("unsupported cached provider")
		}
		for _, k := range []string{"url", "interval", "proxy", "header"} {
			delete(p, k)
		}
		p["health-check"] = object{"enable": false}
	}
	nodes := []string{"DIRECT"}
	for _, v := range sequence(cfg["proxies"]) {
		nodes = append(nodes, str(mapping(v)["name"]))
	}
	cfg["proxy-groups"] = []object{{"name": "DominoDelay-" + digest([]byte(secret))[:16], "type": "select", "proxies": nodes, "use": names(providers)}}
	e = filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if path == root {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "source" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("unexpected cached resource")
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		if rel == "config.json" || rel == "cache.db" || strings.HasPrefix(rel, "cache.db-") {
			return nil
		}
		return copyFile(path, filepath.Join(work, rel), 0600)
	})
	if e != nil {
		return e
	}
	return saveJSON(filepath.Join(work, "config.json"), cfg)
}

// Mihomo can serve /version before it has populated the temporary group.
// Require the generated group and its cached provider members to be visible.
func (c *controller) delayReady(providers map[string]any) bool {
	var snapshot struct{ Proxies map[string]proxy }
	if c.request("GET", "/proxies", nil, &snapshot) != nil {
		return false
	}
	group, ok := snapshot.Proxies["DominoDelay-"+digest([]byte(c.Secret))[:16]]
	if !ok || len(group.All) == 0 {
		return false
	}
	if len(providers) == 0 {
		return true
	}
	var data struct {
		Providers map[string]struct{ Proxies []proxy }
	}
	if c.request("GET", "/providers/proxies", nil, &data) != nil {
		return false
	}
	visible := map[string]bool{}
	for _, name := range group.All {
		visible[name] = true
	}
	for name := range providers {
		nodes := data.Providers[name].Proxies
		if len(nodes) == 0 {
			return false
		}
		for _, node := range nodes {
			if !visible[node.Name] {
				return false
			}
		}
	}
	return true
}

func (a *app) isolated(ctx context.Context, root string) (*controller, func(), error) {
	work, e := os.MkdirTemp("", "domino-test-")
	if e != nil {
		return nil, nil, e
	}
	addr, release, e := reserveDelayAddress()
	if e != nil {
		os.RemoveAll(work)
		return nil, nil, e
	}
	var cmd *exec.Cmd
	var done chan struct{}
	keep := false
	cleanup := func() {
		if done != nil {
			cmd.Process.Kill()
			<-done
		}
		release()
		os.RemoveAll(work)
	}
	defer func() {
		if !keep {
			cleanup()
		}
	}()
	if e = prepareDelayCore(ctx, root, work, addr); e != nil {
		return nil, nil, e
	}
	core := filepath.Join(filepath.Dir(a.data), "mihomo")
	cmd = exec.CommandContext(ctx, core, "-d", work, "-f", filepath.Join(work, "config.json"))
	if e = cmd.Start(); e != nil {
		return nil, nil, e
	}
	done = make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	c, e := (&app{data: work}).connect()
	if e != nil {
		return nil, nil, e
	}
	c.ctx = ctx
	var cfg struct {
		Providers map[string]any `json:"proxy-providers"`
	}
	if e = read(filepath.Join(work, "config.json"), &cfg); e != nil {
		return nil, nil, e
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-done:
			return nil, nil, errors.New("temporary core exited")
		case <-timeout.C:
			return nil, nil, errors.New("temporary core startup timed out")
		case <-time.After(50 * time.Millisecond):
			if c.delayReady(cfg.Providers) {
				keep = true
				return c, func() { c.client.CloseIdleConnections(); cleanup() }, nil
			}
		}
	}
}
