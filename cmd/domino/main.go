// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed assets/*
var assets embed.FS

func printAsset(name string) error {
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		return err
	}
	if strings.HasPrefix(name, "help.") {
		data = append(data, '\n')
	}
	_, err = os.Stdout.Write(data)
	return err
}

const version = "2.0.0-dev"

var legacy = errors.New("command requires the 1.x runtime")

type app struct {
	home, data, prefs string
	zh                bool
}

func newApp(home string) *app {
	data := filepath.Join(home, ".local/share/domino/data")
	if _, err := os.Stat(filepath.Join(data, "config.json")); os.IsNotExist(err) {
		old := filepath.Join(home, ".local/share/robot-clash/data")
		if _, err := os.Stat(filepath.Join(old, "config.json")); err == nil {
			data = old
		}
	}
	a := &app{home: home, data: data, prefs: filepath.Join(home, ".config/domino")}
	var pref struct{ Language string }
	read(filepath.Join(a.prefs, "preferences.json"), &pref)
	lang := os.Getenv("DOMINO_LANG")
	if lang == "" {
		lang = pref.Language
	}
	a.zh = strings.HasPrefix(strings.ToLower(lang), "zh")
	return a
}

func (a *app) tr(en, zh string) string {
	if a.zh {
		return zh
	}
	return en
}

func read(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, dst) != nil {
		return fmt.Errorf("invalid JSON in %s", filepath.Base(path))
	}
	return nil
}

func save(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".domino-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func output(value any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(value)
}

func (a *app) language(args []string) error {
	if len(args) > 1 {
		return legacy
	}
	if len(args) == 1 {
		switch args[0] {
		case "zh", "en":
			a.zh = args[0] == "zh"
		default:
			return legacy
		}
		path := filepath.Join(a.prefs, "preferences.json")
		pref := map[string]json.RawMessage{}
		if err := read(path, &pref); err != nil && !os.IsNotExist(err) {
			return err
		}
		if pref == nil {
			return errors.New("invalid preferences")
		}
		pref["language"], _ = json.Marshal(args[0])
		b, err := json.MarshalIndent(pref, "", "  ")
		if err != nil {
			return err
		}
		if err = save(path, b); err != nil {
			return err
		}
	}
	fmt.Println(a.tr("Interface language: English (en)", "界面语言：简体中文 (zh)"))
	return nil
}

func (a *app) env(unset bool) error {
	names := []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY"}
	if unset {
		fmt.Println("export DOMINO_SHELL_MODE=manual")
		fmt.Println("unset", strings.Join(names, " "))
		return nil
	}
	var config struct {
		Port int `json:"mixed-port"`
	}
	if err := read(filepath.Join(a.data, "config.json"), &config); err != nil {
		return err
	}
	if config.Port < 1024 || config.Port > 65535 {
		return errors.New(a.tr("Invalid proxy port", "代理端口无效"))
	}
	fmt.Println("export DOMINO_SHELL_MODE=manual")
	for i, name := range names {
		value := "localhost,127.0.0.1,::1,.local,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"
		if i < 4 {
			value = fmt.Sprintf("http://127.0.0.1:%d", config.Port)
		} else if i < 6 {
			value = fmt.Sprintf("socks5h://127.0.0.1:%d", config.Port)
		}
		fmt.Printf("export %s=%s\n", name, value)
	}
	return nil
}

func (a *app) run(args []string) error {
	if len(args) >= 2 && args[0] == "--lang" {
		if args[1] != "zh" && args[1] != "en" {
			return legacy
		}
		a.zh = args[1] == "zh"
		args = args[2:]
	}
	if len(args) == 0 {
		return legacy
	}
	command, rest := args[0], args[1:]
	switch command {
	case "-h", "--help":
		if len(rest) == 0 {
			return printAsset("help." + a.tr("en", "zh"))
		}
	case "completion":
		if len(rest) == 1 && (rest[0] == "zsh" || rest[0] == "bash") {
			return printAsset("completion." + rest[0])
		}
	case "--version":
		if len(rest) == 0 {
			fmt.Println(version)
			return nil
		}
	case "lang", "language":
		return a.language(rest)
	case "env":
		if len(rest) == 0 || len(rest) == 1 && rest[0] == "--unset" {
			return a.env(len(rest) > 0)
		}
	case "tun", "shell":
		return a.policy(command, rest)
	case "status":
		if len(rest) == 0 {
			return a.status()
		}
	case "traffic":
		return a.traffic(rest)
	case "add", "rename", "set-url", "remove":
		return a.editProfile(command, rest)
	case "list":
		if len(rest) == 0 || len(rest) == 1 && rest[0] == "--json" {
			return a.list(len(rest) > 0)
		}
	case "mode", "log", "log-level", "nodes", "connections", "rules", "providers", "select":
		return a.manage(command, rest)
	}
	return legacy
}

// During migration only the checkout build uses the sibling 1.x entry point.
// Never resolve "domino" through PATH, which could recurse into this binary.
func compatibility() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	if filepath.Base(dir) != "build" {
		return legacy
	}
	script := filepath.Join(filepath.Dir(dir), "domino")
	if _, err = os.Stat(filepath.Join(filepath.Dir(dir), "src/domino_cli.py")); err != nil {
		return legacy
	}
	return syscall.Exec(script, append([]string{script}, os.Args[1:]...), os.Environ())
}

func main() {
	home, err := os.UserHomeDir()
	if err == nil {
		err = newApp(home).run(os.Args[1:])
	}
	if err == legacy {
		err = compatibility()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Domino:", err)
		os.Exit(1)
	}
}
