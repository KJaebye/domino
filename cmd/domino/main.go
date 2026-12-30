// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

//go:embed assets/*
var assets embed.FS

func printAsset(name string) error {
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		return err
	}
	if strings.HasPrefix(name, "help.") {
		printUsage(string(data))
		return nil
	}
	_, err = os.Stdout.Write(data)
	return err
}

const version = "2.0.1"

var errUsage = errors.New("invalid command or arguments; see domino --help")

type app struct {
	home, data, prefs   string
	zh                  bool
	lockHeld            bool
	machine             bool
	verbose             bool
	shellSummaryPending bool
	view                *workspaceView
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
		return errUsage
	}
	if len(args) == 1 {
		switch args[0] {
		case "zh", "en":
			a.zh = args[0] == "zh"
		default:
			return errUsage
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
	names := proxyNames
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
	for _, name := range names {
		fmt.Printf("export %s=%s\n", name, proxyValue(name, config.Port))
	}
	return nil
}

func (a *app) run(args []string) error {
	if len(args) > 0 && strings.HasPrefix(args[0], "--lang=") {
		args = append([]string{"--lang", strings.TrimPrefix(args[0], "--lang=")}, args[1:]...)
	}
	if len(args) >= 2 && args[0] == "--lang" {
		if args[1] != "zh" && args[1] != "en" {
			return errUsage
		}
		a.zh = args[1] == "zh"
		args = args[2:]
	}
	if len(args) == 0 {
		a.banner("")
		if err := a.overview(); err != nil {
			return err
		}
		if os.Getenv("DOMINO_NO_UPDATE_CHECK") != "1" {
			if err := a.checkUpgrade(false, true); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
		return nil
	}
	if len(args) > 1 && args[len(args)-1] == "--help-all" {
		cmd := args[0]
		if len(args) > 2 && !isCommand(cmd) && !reservedCommand(cmd) {
			cmd = args[1]
		}
		if cmd == "test" || cmd == "delay" {
			return printAsset("test-all." + a.tr("en", "zh"))
		}
	}
	if !a.machine && reservedCommand(args[0]) {
		return errUsage
	}
	if args[0] == "completion" && len(args) >= 3 && args[1] == "--query" && args[2] == "--" {
		mode, values := a.complete(args[3:])
		fmt.Println(mode)
		fmt.Println(strings.Join(values, "\n"))
		return nil
	}
	if !strings.HasPrefix(args[0], "-") && !isCommand(args[0]) && (len(args) == 1 || strings.HasPrefix(args[1], "-")) && (strings.Contains(args[0], "@") || net.ParseIP(strings.Trim(args[0], "[]")) != nil || a.sshAlias(args[0])) {
		return a.remoteCommand(args[0], append([]string{"deploy"}, args[1:]...))
	}
	if len(args) > 1 && !strings.HasPrefix(args[0], "-") && isCommand(args[1]) && !isCommand(args[0]) {
		if duplicate, _ := trailingTarget(args[1:]); duplicate != "" {
			return errUsage
		}
		if localTarget(args[0]) {
			return a.run(args[1:])
		}
		if args[len(args)-1] == "--help" || args[len(args)-1] == "-h" {
			return a.help(args[1 : len(args)-1])
		}
		return a.remoteCommand(args[0], args[1:])
	}
	if args[0] == "deploy" || args[0] == "plan" {
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			return a.remoteCommand(args[1], append([]string{args[0]}, args[2:]...))
		}
	}
	if len(args) > 1 && (args[len(args)-1] == "--help" || args[len(args)-1] == "-h") {
		return a.help(args[:len(args)-1])
	}
	if host, normalized := trailingTarget(args); host != "" {
		if !localTarget(host) {
			return a.remoteCommand(host, normalized)
		}
		args = normalized
	}
	return a.runLocal(args)
}
func (a *app) runLocal(args []string) error {
	command, rest := args[0], args[1:]
	if command == "log-level" && !a.machine {
		return errUsage
	}
	if isCommand(command) && command != "completion" {
		normalized := make([]string, 0, len(rest))
		for _, word := range rest {
			if word == "--verbose" {
				a.verbose = true
				continue
			}
			if word == "--batch" {
				switch command {
				case "init", "install", "rollback", "catch", "start", "stop", "restart", "logs", "tun", "proxy", "uninstall":
				default:
					continue
				}
			}
			if strings.HasPrefix(word, "--") {
				if key, val, ok := strings.Cut(word, "="); ok && strings.Contains(" --url --node --group --set --match --lines --close --update --kind --import-current --service ", " "+key+" ") {
					if val == "" || strings.HasPrefix(val, "--") {
						return errUsage
					}
					normalized = append(normalized, key, val)
					continue
				}
			}
			normalized = append(normalized, word)
		}
		rest = normalized
	}
	if a.verbose && !a.machine {
		fmt.Fprintln(os.Stderr, "Domino", version, "·", command, "·", clean(filepath.Dir(a.data)))
	}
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
	case "ui":
		if len(rest) == 0 {
			return a.ui("")
		}
	case "configs":
		if len(rest) > 0 && strings.HasPrefix(rest[0], "--") {
			return a.configFlags(rest)
		}
		if len(rest) == 0 {
			return a.list(false)
		}
		switch rest[0] {
		case "list", "add", "remove", "update", "switch", "rename", "set-url":
			return a.runLocal(rest)
		}
	case "select":
		return a.selectNode(rest)
	case "lang", "language":
		return a.language(rest)
	case "shell-sync", "shell-summary":
		return a.syncShell(command == "shell-summary")
	case "env":
		if len(rest) == 0 || len(rest) == 1 && rest[0] == "--unset" {
			return a.env(len(rest) > 0)
		}
	case "tun":
		return a.tunCommand(rest)
	case "shell":
		return a.policy(command, rest)
	case "upgrade":
		return a.upgrade(rest)
	case "uninstall":
		return a.uninstall(rest)
	case "catch":
		return a.capture(rest)
	case "init", "install":
		return a.install(rest)
	case "export":
		return a.export(rest)
	case "test", "delay":
		return a.delay(rest)
	case "scan":
		return a.scan(rest)
	case "doctor":
		return a.doctor(rest)
	case "rules":
		return a.ruleCommand(rest)
	case "rollback":
		return a.rollback(rest)
	case "proxy":
		return a.proxyCommand(rest)
	case "start", "stop", "restart", "logs":
		return a.serviceCommand(command, rest)
	case "status":
		if len(rest) == 1 && rest[0] == "--json" {
			result, err := a.statusJSON(true)
			if err != nil {
				return err
			}
			return output(result)
		}
		if len(rest) == 0 {
			return a.status()
		}
	case "traffic":
		return a.traffic(rest)
	case "add", "rename", "set-url", "remove":
		return a.editProfile(command, rest)
	case "switch", "update":
		return a.subscriptionCommand(command, rest)
	case "list":
		if len(rest) > 0 {
			if _, pos, e := arguments(rest, "json refresh-usage", "import-current"); e != nil || len(pos) > 0 {
				return errUsage
			}
			return a.configFlags(rest)
		}
		return a.list(false)
	case "mode", "log", "log-level", "nodes", "connections", "providers":
		return a.manage(command, rest)
	}
	return errUsage
}

func main() {
	home, err := os.UserHomeDir()
	if err == nil {
		a := newApp(home)
		args := os.Args[1:]
		if filepath.Base(os.Args[0]) == "domino-install" {
			args = append([]string{"init"}, args...)
		}
		if len(args) == 1 && args[0] == "--workspace-read" {
			err = a.workspaceWorker()
		} else if len(args) == 1 && args[0] == "--sync-runtime" {
			var path string
			if path, err = runningCLI(); err == nil {
				_, err = a.syncRuntime(path)
			}
		} else if isMachine(args) {
			a.machine = true
			os.Exit(a.agent(args))
		} else {
			spaced := terminalSpacing(args)
			if spaced {
				fmt.Println()
			}
			err = a.run(args)
			if spaced && err == nil && !a.shellSummaryPending {
				fmt.Println()
			}
		}
	}

	if err != nil {
		if errors.Is(err, errScanUnchecked) {
			os.Exit(3)
		}
		fmt.Fprintln(os.Stderr, "Domino:", err)
		os.Exit(1)
	}
}
