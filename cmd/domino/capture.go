// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/term"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type capturedSource struct {
	path    string
	raw     []byte
	profile object
	picks   map[string]string
}

func (a *app) captureInput(path string, opts options, live bool) (*capturedSource, error) {
	path, err := filepath.Abs(a.expand(path))
	if err != nil {
		return nil, err
	}
	if err = noLinks(path, filepath.Dir(path)); err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{".local/share/domino", ".local/share/robot-clash", ".local/share/domino-backups", ".config/domino"} {
		root := filepath.Join(a.home, dir)
		if real, e := filepath.EvalSymlinks(root); e == nil {
			root = real
		}
		if resolved == root || strings.HasPrefix(resolved, root+"/") {
			return nil, errors.New("choose an external configuration")
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 && !v2rayFile(path) {
		return nil, errors.New("invalid capture source")
	}
	b, err := readProfile(path)
	if err != nil {
		return nil, err
	}
	doc, err := document(b)
	if err != nil {
		return nil, err
	}
	input := &capturedSource{path: path, raw: b, profile: doc}
	if live && (!a.savedClient(path) || opts["controller"] != "" || opts["controller-socket"] != "") {
		input.picks, err = sourceSelections(doc, path, opts)
		if err != nil {
			return nil, err
		}
	}
	if _, err = independent(doc, 17897, "127.0.0.1:19091", "preview"); err != nil {
		return nil, err
	}
	return input, nil
}

func (a *app) capture(args []string) error {
	opts, pos, err := arguments(args, sourceFlags, sourceValues)
	if err != nil || len(pos) > 1 || len(pos) == 1 && (pos[0] != "all" || opts["source"] != "") || opts["subscription"] != "" {
		return errUsage
	}
	if !term.IsTerminal(0) && opts["yes"] == "" {
		return errors.New("confirmation requires --yes")
	}
	_, statErr := os.Stat(filepath.Join(a.data, "config.json"))
	initial := os.IsNotExist(statErr)
	if statErr != nil && !initial {
		return statErr
	}
	if initial && runtime.GOOS == "linux" && !term.IsTerminal(0) && opts["batch"] == "" {
		return errors.New("noninteractive installation requires --batch")
	}
	paths := []string{}
	if opts["source"] != "" {
		paths = []string{a.expand(opts["source"])}
	} else {
		for _, path := range a.sources() {
			if _, e := a.captureInput(path, opts, false); e == nil {
				paths = append(paths, path)
			}
		}
	}
	if len(paths) == 0 {
		return errors.New(a.tr("No compatible profiles found", "未发现兼容配置"))
	}
	if len(pos) == 0 && len(paths) > 1 {
		if !term.IsTerminal(0) || !term.IsTerminal(1) {
			return errors.New("specify --source or catch all")
		}
		all := a.tr("All profiles", "全部配置")
		selected, e := a.pick(a.tr("Profile", "配置"), append(paths, all))
		if e != nil || selected == "" {
			return e
		}
		if selected != all {
			paths = []string{selected}
		}
	}
	first, err := a.captureInput(paths[0], opts, initial)
	if err != nil {
		return err
	}
	if opts["yes"] == "" {
		fmt.Println(clean(first.path), "·", len(paths), a.tr("profiles", "份配置"), "·", len(first.picks), a.tr("selections", "项节点选择"))
	}
	if err = confirm(a.tr("Import profiles and start Domino?", "导入配置并启动 Domino？"), opts); err != nil {
		return err
	}
	added, skipped, failed := 0, 0, 0
	if initial {
		opts["source"] = first.path
		if info, e := vergeProfile(first.path); e == nil {
			opts["name"] = info.name
		}
		if err = a.installOptions(opts, first); err != nil {
			return err
		}
		added++
	}
	for i, path := range paths {
		if i == 0 && initial {
			continue
		}
		source := first
		if i > 0 {
			source, err = a.captureInput(path, opts, false)
		}
		if err == nil {
			err = a.locked(func() error {
				item, changed, e := a.saveCapture(source, opts)
				if e != nil {
					return e
				}
				if changed {
					added++
				} else {
					skipped++
				}
				fmt.Println("✓", clean(item.text("name")))
				return nil
			})
		}
		if err != nil {
			if len(paths) == 1 {
				return err
			}
			failed++
			fmt.Fprintln(os.Stderr, clean(filepath.Base(path)), a.tr("capture failed", "捕获失败"))
		}
	}
	if added+skipped > 0 {
		var flags []string
		if opts["batch"] != "" {
			flags = []string{"--batch"}
		}
		if err = a.serviceCommand("start", flags); err != nil {
			return fmt.Errorf("%s: %w", a.tr("Saved, but could not start Domino", "配置已保存，但启动失败"), err)
		}
	}
	fmt.Printf(a.tr("Added or updated %d · skipped %d · failed %d\n", "新增或更新 %d · 跳过 %d · 失败 %d\n"), added, skipped, failed)
	if failed > 0 {
		return errors.New(a.tr("Some profiles failed", "部分配置捕获失败"))
	}
	return nil
}
func captureDigest(root string) (string, error) {
	meta, e := verifySource(root)
	if e != nil || meta == nil {
		return "", invalidSnapshot
	}
	b, e := os.ReadFile(filepath.Join(root, "config.json"))
	if e != nil {
		return "", e
	}
	raw, e := document(b)
	if e != nil {
		return "", e
	}
	if raw["mode"] == "direct" {
		raw["mode"] = "rule"
	}
	cfg, e := independent(raw, 17897, "127.0.0.1:19091", "")
	if e != nil {
		return "", e
	}
	delete(cfg, "secret")
	var files map[string]string
	if e = json.Unmarshal(meta["files"], &files); e != nil {
		return "", e
	}
	delete(files, "config.json")
	needed := geoRequirements(raw, root)
	for _, name := range geoNames {
		if !needed[name] {
			delete(files, name)
		}
	}
	value, e := canonical(object{"config": cfg, "files": files})
	if e != nil {
		return "", e
	}
	return digest(value), nil
}
func (s *subscriptions) uniqueName(base string) (string, error) {
	if !validName(base) {
		base = "Domino"
	}
	if s.find(base) == nil {
		return base, nil
	}
	runes := []rune(base)
	if len(runes) > 93 {
		runes = runes[:93]
	}
	for {
		id, e := token()
		if e != nil {
			return "", e
		}
		name := string(runes) + "-" + id[:6]
		if s.find(name) == nil {
			return name, nil
		}
	}
}
func (a *app) saveCapture(source *capturedSource, opts options) (record, bool, error) {
	s, e := a.subscriptions()
	if e != nil {
		return nil, false, e
	}
	item := record{}
	item.put("kind", "snapshot")
	if e = a.prepareProfile(s, item, source.path, source.raw, opts); e != nil {
		return nil, false, e
	}
	root := s.cache(item)
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(root)
		}
	}()
	meta, e := verifySource(filepath.Join(root, "source"))
	if e != nil {
		return nil, false, e
	}
	hash, e := captureDigest(filepath.Join(root, "source"))
	if e != nil {
		return nil, false, e
	}
	existing := -1
	for i, other := range s.items {
		if other.text("revision") == "" {
			continue
		}
		oldHash, e := captureDigest(filepath.Join(s.cache(other), "source"))
		if e == nil && oldHash == hash {
			return other, false, nil
		}
		if other.text("id") != s.active && other.text("kind") == "snapshot" && other.text("source_identity") == meta.text("identity") {
			existing = i
		}
	}
	if existing >= 0 {
		old := s.items[existing]
		item.put("id", old.text("id"))
		item.put("name", old.text("name"))
		s.items[existing] = item
	} else {
		name := meta.text("profile_name")
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(source.path), filepath.Ext(source.path))
		}
		name, e = s.uniqueName(name)
		if e != nil {
			return nil, false, e
		}
		id, e := token()
		if e != nil {
			return nil, false, e
		}
		item.put("name", name)
		item.put("id", id)
		s.items = append(s.items, item)
	}
	if e = s.save(); e != nil {
		return nil, false, e
	}
	keep = true
	return item, true, nil
}
