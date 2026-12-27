// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type changes map[string][]byte

func (files changes) put(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	files[path] = b
	return nil
}
func (a *app) backups() string { return filepath.Join(a.home, ".local/share/domino-backups") }

type journalEntry struct {
	Name   string `json:"name"`
	Exists bool   `json:"exists"`
}

func (a *app) snapshot(files changes, kind string) (string, error) {
	root := a.backups()
	if err := noLinks(root); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	path, err := os.MkdirTemp(root, kind+"-")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(path)
		}
	}()
	var entries []journalEntry
	for i, name := range names(files) {
		if err = noLinks(name, filepath.Dir(name)); err != nil {
			return "", err
		}
		body, e := os.ReadFile(name)
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
		entries = append(entries, journalEntry{Name: name, Exists: e == nil})
		if e == nil {
			if err = save(filepath.Join(path, fmt.Sprintf("file-%d", i)), body); err != nil {
				return "", err
			}
		}
	}
	if err = saveJSON(filepath.Join(path, "files.json"), entries); err != nil {
		return "", err
	}
	keep = true
	return path, nil
}
func (a *app) loadSnapshot(path string) (changes, error) {
	var entries []journalEntry
	if err := read(filepath.Join(path, "files.json"), &entries); err != nil {
		return nil, err
	}
	result := changes{}
	for i, item := range entries {
		name := filepath.Clean(item.Name)
		if !(strings.HasPrefix(name, a.data+"/") || strings.HasPrefix(name, a.prefs+"/")) {
			return nil, errors.New("invalid backup path")
		}
		if err := noLinks(filepath.Dir(name), name); err != nil {
			return nil, err
		}
		if !item.Exists {
			result[name] = nil
			continue
		}
		b, err := os.ReadFile(filepath.Join(path, fmt.Sprintf("file-%d", i)))
		if err != nil {
			return nil, err
		}
		result[name] = b
	}
	return result, nil
}
func (files changes) write() error {
	for _, name := range names(files) {
		if files[name] == nil {
			if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else if err := save(name, files[name]); err != nil {
			return err
		}
	}
	return nil
}
func (a *app) validate(data []byte) error {
	return validateWithCore(filepath.Join(filepath.Dir(a.data), "mihomo"), a.data, data)
}
func validateWithCore(core, dir string, data []byte) error {
	f, err := os.CreateTemp(dir, ".candidate-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err = exec.CommandContext(ctx, core, "-t", "-d", dir, "-f", f.Name()).Run(); err != nil {
		return fmt.Errorf("Mihomo configuration validation failed: %w", err)
	}
	return nil
}
func (c *controller) selections() (map[string]string, error) {
	var live struct{ Proxies map[string]proxy }
	if err := c.request("GET", "/proxies", nil, &live); err != nil {
		return nil, err
	}
	picks := map[string]string{}
	for name, item := range live.Proxies {
		if selectable(item.Type) && item.Now != nil {
			picks[name] = *item.Now
		}
	}
	return picks, nil
}
func (c *controller) reload(path string, picks map[string]string) error {
	c.client.Timeout = 45 * time.Second
	if err := c.request("PUT", "/configs?force=true", object{"path": path}, nil); err != nil {
		return err
	}
	return c.restoreSelections(picks)
}

func (c *controller) restoreSelections(picks map[string]string) error {
	if len(picks) == 0 {
		return nil
	}
	var live struct{ Proxies map[string]proxy }
	if err := c.request("GET", "/proxies", nil, &live); err != nil {
		return err
	}
	for _, name := range names(picks) {
		item := live.Proxies[name]
		if !selectable(item.Type) {
			continue
		}
		for _, choice := range item.All {
			if choice != picks[name] {
				continue
			}
			key, err := segment(name)
			if err != nil {
				return err
			}
			if err = c.request("PUT", "/proxies/"+key, object{"name": choice}, nil); err != nil {
				return err
			}
			var selected proxy
			if err = c.request("GET", "/proxies/"+key, nil, &selected); err != nil {
				return err
			}
			if selected.Now == nil || *selected.Now != choice {
				return errors.New("node selection readback mismatch")
			}
			break
		}
	}
	return nil
}
func (a *app) commitConfig(kind string, c *controller, files changes, previous, selected map[string]string) (string, error) {
	path := filepath.Join(a.data, "config.json")
	backup, err := a.snapshot(files, kind)
	if err != nil {
		return "", err
	}
	before, err := a.loadSnapshot(backup)
	if err != nil {
		return "", err
	}
	pending := filepath.Join(a.prefs, "pending-config.json")
	if err = saveJSON(pending, object{"backup": filepath.Base(backup), "selections": previous}); err != nil {
		return "", err
	}
	resources := changes{}
	for name, value := range files {
		if strings.HasPrefix(name, filepath.Join(a.data, "subscription-resources")+"/") || strings.HasPrefix(name, filepath.Join(a.data, "certs")+"/") || filepath.Ext(name) == ".mmdb" || filepath.Ext(name) == ".dat" {
			resources[name] = value
		}
	}
	err = resources.write()
	if err == nil {
		err = a.validate(files[path])
	}
	if err == nil {
		err = files.write()
	}
	attempted := err == nil
	if attempted {
		err = c.reload(path, selected)
	}
	if err != nil {
		if before.write() != nil || attempted && c.reload(path, previous) != nil {
			return "", fmt.Errorf("configuration recovery incomplete: %s", backup)
		}
		if e := os.Remove(pending); e != nil {
			return "", e
		}
		return "", fmt.Errorf("configuration rolled back: %w", err)
	}
	if err = os.Remove(pending); err != nil {
		return "", err
	}
	return backup, nil
}
func (a *app) rollback(args []string) error {
	opts, pos, e := arguments(args, "batch", "backup")
	if e != nil || len(pos) != 0 {
		return errUsage
	}
	id := opts["backup"]
	return a.locked(func() error {
		dir, err := a.backupDirectory(id)
		if err != nil {
			return err
		}
		if _, e := os.Stat(filepath.Join(dir, "runtime", "cli", "domino")); e == nil {
			return a.restoreInstallation(dir, opts)
		}
		files, err := a.loadSnapshot(dir)
		if err != nil {
			return err
		}
		c, err := a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		picks, err := c.selections()
		if err != nil {
			return err
		}
		_, err = a.commitConfig("rollback", c, files, picks, picks)
		if err == nil {
			fmt.Println(a.tr("Restored", "已恢复"), id)
		}
		return err
	})
}

func (a *app) recoverConfig() error {
	pending := filepath.Join(a.prefs, "pending-config.json")
	var state struct {
		Backup     string
		Selections map[string]string
	}
	if err := read(pending, &state); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if filepath.Base(state.Backup) != state.Backup || strings.HasPrefix(state.Backup, ".") {
		return errors.New("invalid recovery record")
	}
	files, err := a.loadSnapshot(filepath.Join(a.backups(), state.Backup))
	if err != nil {
		return err
	}
	if err = files.write(); err != nil {
		return err
	}
	if active, _ := a.service().state(); active {
		c, err := a.connect()
		if err != nil {
			return err
		}
		defer c.client.CloseIdleConnections()
		if err = c.reload(filepath.Join(a.data, "config.json"), state.Selections); err != nil {
			return err
		}
	}
	return os.Remove(pending)
}

func (a *app) backupDirectory(id string) (string, error) {
	if id == "" {
		entries, err := os.ReadDir(a.backups())
		if err != nil {
			return "", err
		}
		var folders []os.FileInfo
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return "", err
			}
			if _, err = os.Stat(filepath.Join(a.backups(), info.Name(), "files.json")); err == nil {
				folders = append(folders, info)
			}
		}
		if len(folders) == 0 {
			return "", errors.New("no configuration backups")
		}
		sort.Slice(folders, func(i, j int) bool { return folders[i].ModTime().After(folders[j].ModTime()) })
		id = folders[0].Name()
	}
	if id == "" || filepath.Base(id) != id || id == "." || id == ".." {
		return "", errUsage
	}
	dir := filepath.Join(a.backups(), id)
	if err := noLinks(dir); err != nil {
		return "", err
	}
	return dir, nil
}
