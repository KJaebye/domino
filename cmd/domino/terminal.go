// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"

	"errors"
	"fmt"
	"golang.org/x/term"
	"io"
	"os"
	"path/filepath"

	"strings"
	"sync"
	"time"
)

func promptSecret(prompt string) (string, error) {
	if !term.IsTerminal(0) {
		return "", errors.New("use --url for noninteractive input")
	}
	fmt.Fprint(os.Stderr, prompt)
	data, err := term.ReadPassword(0)
	fmt.Fprintln(os.Stderr)
	return string(data), err
}

func (a *app) choose(label string, items []string, query string) (string, error) {
	matches := []string{}
	for _, name := range items {
		if query != "" && query == name {
			return name, nil
		}
		if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
			matches = append(matches, name)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		return "", errors.New(a.tr("No matches", "没有匹配项"))
	}
	if !term.IsTerminal(0) {
		return "", errors.New(a.tr("Specify an exact name and --group", "请指定完整名称和 --group"))
	}
	if term.IsTerminal(1) {
		choice, e := a.pick(label, matches)
		if choice == "" && e == nil {
			return "", errors.New(a.tr("Cancelled", "已取消"))
		}
		return choice, e
	}
	return "", errors.New("terminal output required")
}

func (a *app) selectNode(args []string) error {
	var group, node string
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		switch word {
		case "--group", "--node":
			if len(args) == 0 {
				return errUsage
			}
			if word == "--group" {
				group = args[0]
			} else {
				node = args[0]
			}
			args = args[1:]
		default:
			if node != "" || strings.HasPrefix(word, "-") {
				return errUsage
			}
			node = word
		}
	}
	if node == "" && !term.IsTerminal(0) {
		return errUsage
	}
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	var live struct{ Proxies map[string]proxy }
	if err = c.request("GET", "/proxies", nil, &live); err != nil {
		return err
	}
	var cfg struct{ Mode string }
	if err = c.request("GET", "/configs", nil, &cfg); err != nil {
		return err
	}
	groups := []string{}
	for _, name := range names(live.Proxies) {
		item := live.Proxies[name]
		if !selectable(item.Type) || name == "GLOBAL" && cfg.Mode != "global" && group != "GLOBAL" {
			continue
		}
		for _, v := range item.All {
			if strings.Contains(strings.ToLower(v), strings.ToLower(node)) {
				groups = append(groups, name)
				break
			}
		}
	}
	group, err = a.choose(a.tr("Group", "策略组"), groups, group)
	if err != nil {
		return err
	}
	node, err = a.choose(a.tr("Node", "节点"), live.Proxies[group].All, node)
	if err != nil {
		return err
	}
	return a.locked(func() error { return c.nodes(options{"group": group, "node": node}) })
}

func (a *app) ui(target string) error {
	if !term.IsTerminal(0) || !term.IsTerminal(1) {
		return a.help(nil)
	}
	notice := a.workspaceBanner(target)
	fmt.Println(a.tr("Enter /help for commands, /exit to leave.", "输入 /help 查看命令，/exit 退出。"))
	reader := &workspaceReader{}
	editor := a.workspaceEditor(reader)
	inline := false
	for {
		old, err := term.MakeRaw(0)
		if err != nil {
			return err
		}
		if width, height, e := term.GetSize(1); e == nil && width > 0 && height > 0 {
			editor.SetSize(width, height)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		show := inline
		if show {
			fmt.Print("\r\n\r\n\r\n")
		}
		wg.Add(1)
		go func() { defer wg.Done(); a.workspaceTraffic(ctx, editor, show, notice) }()
		reader.escape = func() {
			if !inline {
				return
			}
			cancel()
			wg.Wait()
			inline = false
			editor.SetPrompt(workspacePrompt)
			editor.Write([]byte("\033[3A\033[J"))
		}
		reader.clear = func() {
			cancel()
			wg.Wait()
			editor.SetPrompt(workspacePrompt)
			editor.Write([]byte("\033[2J\033[H"))
		}
		line, err := editor.ReadLine()
		cancel()
		wg.Wait()
		editor.SetPrompt(workspacePrompt)
		if e := term.Restore(0, old); e != nil {
			return e
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		// Do not retain subscription or controller credentials in editor history.
		if strings.Contains(line, "://") || strings.Contains(line, "--url") || strings.Contains(line, "--controller") {
			editor = a.workspaceEditor(reader)
		}
		words, e := workspaceArgs(line)
		if e != nil {
			fmt.Fprintln(os.Stderr, a.tr("Unknown command or invalid arguments. Enter /help.", "未知命令或参数有误，输入 /help 查看可用操作。"))
			continue
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "exit":
			return nil
		case "clear":
			fmt.Print("\033[2J\033[H")
			continue
		case "refresh":
			notice = a.workspaceBanner(target)
			continue
		case "help":
			fmt.Println(a.tr("Workspace commands", "控制台命令"))
			fmt.Println("/" + strings.ReplaceAll(workspaceCommands, " ", "  /"))
			fmt.Println(a.tr("Tab completes · ↑ ↓ select · Enter accepts · Esc cancels", "Tab 补全 · ↑ ↓ 选择 · 回车确认 · Esc 取消"))
			continue
		}
		words, e = a.workspaceActions(words)
		if e == nil && len(words) > 0 {
			if len(words) == 2 && words[0] == "traffic" && words[1] == "--inline" {
				inline = !inline
				continue
			}
			if words[0] == "traffic" {
				inline = false
			}
			e = a.runLocal(words)
			if e == nil {
				switch words[0] {
				case "start", "restart", "stop", "proxy", "language", "switch", "uninstall":
					notice = a.workspaceBanner(target)
				}
			}
		}
		if errors.Is(e, errWorkspaceExit) {
			return nil
		}
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
		}
	}
}

const workspacePrompt = "domino › "

func (a *app) workspaceEditor(reader *workspaceReader) *term.Terminal {
	editor := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{reader, os.Stdout}, workspacePrompt)
	editor.AutoCompleteCallback = a.completeWorkspace
	return editor
}

func (a *app) banner(target string) {
	width, _, _ := term.GetSize(1)
	if width == 0 {
		width = 100
	}
	logo, _ := assets.ReadFile("assets/logo.txt")
	lines := strings.Split(strings.TrimSpace(string(logo)), "\n")
	if target == "" {
		target = "localhost"
	}
	meta := []string{"Domino  v" + version, target}
	if target == "localhost" {
		state := a.tr("Not initialized", "未初始化")
		var cfg struct {
			Port int `json:"mixed-port"`
			Mode string
		}
		if read(filepath.Join(a.data, "config.json"), &cfg) == nil {
			state = a.tr("Controller offline", "接口离线")
			if c, err := a.connect(); err == nil {
				c.client.Timeout = 400 * time.Millisecond
				var live struct{ Mode string }
				if c.request("GET", "/configs", nil, &live) == nil {
					cfg.Mode = live.Mode
					state = a.tr("Controller online · Exit unchecked", "接口在线 · 出网未检测")
				}
				c.client.CloseIdleConnections()
			}
			meta[1] += "  ·  " + clean(cfg.Mode)
			if s, err := a.subscriptions(); err == nil {
				for _, item := range s.items {
					if item.text("id") == s.active {
						meta[1] += "  ·  " + clean(item.text("name"))
					}
				}
			}
			state += fmt.Sprintf("  ·  :%d", cfg.Port)
		}
		meta = append(meta, "● "+state)
	}
	logoWidth := 0
	for _, line := range lines {
		if len([]rune(line)) > logoWidth {
			logoWidth = len([]rune(line))
		}
	}
	if width > logoWidth+45 {
		offset := (len(lines) - len(meta)) / 2
		for i, line := range lines {
			text := ""
			if i >= offset && i-offset < len(meta) {
				text = meta[i-offset]
			}
			fmt.Printf("  %-*s    %s\n", logoWidth, line, text)
		}
		return
	}
	if width > logoWidth+2 {
		fmt.Print(string(logo))
	}
	for _, line := range meta {
		fmt.Println(" ", line)
	}
}
