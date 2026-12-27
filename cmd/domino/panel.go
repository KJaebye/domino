// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"context"
	"fmt"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"os"
	"strings"
	"unicode/utf8"
)

type panelAction struct{ key, label string }

// Wait briefly so resize events are handled even without keyboard input.
func inputReady(r *bufio.Reader) (bool, error) {
	if r.Buffered() > 0 {
		return true, nil
	}
	fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 120)
	if err == unix.EINTR {
		return false, nil
	}
	return n > 0, err
}

func panelKey(r *bufio.Reader) (string, error) {
	ch, _, err := r.ReadRune()
	if err != nil {
		return "", err
	}
	if ch != 27 {
		return string(ch), nil
	}
	if r.Buffered() == 0 {
		fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
		n, e := unix.Poll(fds, 70)
		if n == 0 || e != nil {
			return "\x1b", e
		}
	}
	if next, e := r.Peek(1); e != nil || next[0] != '[' && next[0] != 'O' {
		return "\x1b", nil
	}
	seq := "\x1b"
	for len(seq) < 40 {
		b, e := r.ReadByte()
		if e != nil {
			return "", e
		}
		seq += string(b)
		if len(seq) > 2 && b >= 0x40 && b <= 0x7e {
			break
		}
		if len(seq) == 2 && b != '[' && b != 'O' {
			break
		}
	}
	return seq, nil
}
func (a *app) panel(title string, items []string, selected int, buttons func(int) []panelAction, entries ...menuItem) (int, string, error) {
	state, err := term.MakeRaw(0)
	if err != nil {
		return 0, "", err
	}
	defer term.Restore(0, state)
	v := a.view
	if v == nil {
		v = &workspaceView{app: a, info: a.workspaceInfo("", true), input: bufio.NewReader(os.Stdin)}
		v.enter()
		defer v.leave()
	}
	fmt.Print("\033[?1000h\033[?1006h")
	defer fmt.Print("\033[?1006l\033[?1000l")
	reader := v.input
	defer func() { v.previous = nil }()
	action := -1
	query := ""
	var pending chan string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	delays := map[int]string{}
	testing := -1
redraw:
	for {
		width, height := screenSize()
		var matches []int
		for i, name := range items {
			if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
				matches = append(matches, i)
			}
		}
		if selected >= len(matches) {
			selected = len(matches) - 1
		}
		if selected < 0 {
			selected = 0
		}
		current := -1
		if len(matches) > 0 {
			current = matches[selected]
		}
		actions := buttons(current)
		if action >= len(actions) {
			action = -1
		}
		first := selected - 4
		if first < 0 {
			first = 0
		}
		lines := []viewLine{{"  " + clean(title), muted}}
		hint := a.tr("↑↓ / click to select · Enter confirm · Esc cancel", "↑↓ / 点击选择 · Enter 确认 · Esc 取消")
		if len(actions) > 0 {
			hint = a.tr("↑↓ profile · Tab actions · ←→ choose · Enter run · Esc back", "↑↓ 选配置 · Tab 操作栏 · ←→ 选操作 · Enter 执行 · Esc 返回")
		}
		if width < 80 {
			hint = a.tr("Tab actions · Enter confirm · Esc back", "Tab 操作 · Enter 确认 · Esc 返回")
		}
		maxRows := height - len(a.workspaceHeader(v.info, width, height)) - 10
		if len(actions) > 0 {
			maxRows -= 3
		}
		if maxRows > 7 {
			maxRows = 7
		}
		if maxRows < 1 {
			maxRows = 1
		}
		if selected-first >= maxRows {
			first = selected - maxRows + 1
		}
		for i := first; i < len(matches) && i < first+maxRows; i++ {
			label := clean(items[matches[i]])
			if delay := delays[matches[i]]; delay != "" {
				label += "  ·  " + delay
			}
			if !strings.HasPrefix(label, "● ") && !strings.HasPrefix(label, "  ") {
				label = "  " + label
			}
			prefix, tone := "   ", ""
			if strings.HasPrefix(label, "● ") {
				tone = success
			}
			if i == selected {
				prefix = " › "
				tone = highlight
			}
			lines = append(lines, viewLine{prefix + label, tone})
		}
		count := len(lines) - 1
		if count == 0 && len(actions) > 0 && len(items) == 0 {
			lines = append(lines, viewLine{a.tr("  The profile library is empty; add a profile below.", "  配置库为空，可在下方添加配置。"), muted})
		} else if count == 0 {
			lines = append(lines, viewLine{a.tr("  No matches. Keep typing or press Esc.", "  没有匹配项；继续输入或按 Esc 返回。"), muted})
		}
		type hit struct{ x, y, end, index int }
		var hits []hit
		if len(actions) > 0 {
			lines = append(lines, viewLine{})
			label := a.tr("No profile selected", "未选择配置")
			if current >= 0 {
				label = strings.TrimSpace(strings.TrimPrefix(clean(items[current]), "● "))
			}
			lines = append(lines, viewLine{a.tr("  Target profile: ", "  操作对象：") + label, muted})
			bar := "  "
			for i, button := range actions {
				text := "[ " + button.label + " ]"
				if i == action {
					text = "› " + button.label + " ‹"
				}
				if textWidth(bar+text) >= width {
					lines = append(lines, viewLine{bar, brand})
					bar = "  "
				}
				x := textWidth(bar) + 1
				hits = append(hits, hit{x, len(lines), x + textWidth(text), i})
				bar += text + " "
			}
			lines = append(lines, viewLine{bar, brand})
		}
		origin := v.draw(query, len(query), lines, hint)
		for {
			select {
			case value := <-pending:
				delays[testing] = value
				pending = nil
				continue redraw
			default:
			}
			ready, err := inputReady(reader)
			if err != nil {
				return 0, "", err
			}
			if w, h := screenSize(); w != width || h != height {
				v.previous = nil
				continue redraw
			}
			if ready {
				break
			}
		}
		k, e := panelKey(reader)
		if e != nil {
			return 0, "", e
		}
		if strings.HasPrefix(k, "\033[<") {
			var b, col, row int
			if _, err := fmt.Sscanf(k[:len(k)-1], "\033[<%d;%d;%d", &b, &col, &row); err != nil {
				continue
			}
			release := strings.HasSuffix(k, "m")
			if (b == 0) != release {
				continue
			}
			if b == 64 {
				k = "\033[A"
			} else if b == 65 {
				k = "\033[B"
			} else if b == 0 {
				for _, h := range hits {
					if origin+h.y == row && col >= h.x && col < h.end {
						return current, actions[h.index].key, nil
					}
				}
				if row > origin && row <= origin+count {
					selected = first + row - origin - 1
					if len(actions) == 0 {
						return matches[selected], "select", nil
					}
					action = 0
				}
				continue
			}
		}
		switch k {
		case "\x04":
			return -1, "", errWorkspaceExit
		case "\x14":
			if current >= 0 && current < len(entries) && pending == nil {
				args := entries[current].args
				if len(args) >= 3 && args[len(args)-2] == "--node" {
					testing = current
					delays[current] = a.tr("Testing…", "检测中…")

					pending = make(chan string, 1)
					worker := *a
					go func(ch chan string, node string) { ch <- worker.pickerDelay(ctx, node) }(pending, args[len(args)-1])
				}
			} else if current >= 0 && len(actions) > 0 {
				return current, "test", nil
			}
		case "\x03", "\x1b":
			if action >= 0 {
				action = -1
				continue
			}
			return -1, "", nil
		case "\033[15~":
			return current, "refresh", nil
		case "\033[A", "\033OA":
			selected--
			if selected < 0 {
				selected = len(matches) - 1
			}
			action = -1
		case "\033[B", "\033OB":
			selected++
			if selected >= len(matches) {
				selected = 0
			}
			action = -1
		case "\t":
			if action < 0 && len(actions) > 0 {
				action = 0
			} else {
				action = -1
			}
		case "\033[C", "\033OC":
			if len(actions) > 0 {
				action = (action + 1) % len(actions)
			}
		case "\033[D", "\033OD":
			if len(actions) > 0 {
				if action < 0 {
					action = 0
				}
				action = (action + len(actions) - 1) % len(actions)
			}
		case "\r", "\n":
			if action >= 0 {
				return current, actions[action].key, nil
			}
			if len(actions) > 0 {
				action = 0
				continue
			}
			if current >= 0 {
				return current, "select", nil
			}
		case "\x7f", "\b":
			_, n := utf8.DecodeLastRuneInString(query)
			query = query[:len(query)-n]
			selected = 0
		default:
			if utf8.RuneCountInString(k) == 1 && k >= " " {
				query += k
				selected = 0
				action = -1
			}
		}
	}
}
func (a *app) pick(title string, items []string) (string, error) {
	for {
		i, key, e := a.panel(title, items, 0, func(int) []panelAction { return nil })
		if e != nil || key == "" {
			return "", e
		}
		if i >= 0 && key == "select" {
			return items[i], nil
		}
	}
}

// The positional form "update all" is reserved for the bulk action.
func profileUpdate(name string) []string {
	if name == "all" {
		return []string{"configs", "--update", "all"}
	}
	return []string{"update", name}
}

func (a *app) configPanel() error {
	v := a.view
	defer func() { v.formRows = nil; v.masked = false }()
	keep := ""
	index := 0
	title := ""
	for {
		s, e := a.subscriptions()
		if e != nil {
			return e
		}
		v.formRows = nil
		var names []string
		active := a.tr("Not initialized", "未初始化")
		for pos, item := range s.items {
			if keep != "" && item.text("id") == keep {
				index = pos
			}
			mark := "  "
			if item.text("id") == s.active {
				mark = "● "
				active = item.text("name")
			}
			names = append(names, mark+item.text("name"))
		}
		if title == "" {
			title = fmt.Sprintf(a.tr("Profile management · %d %s · current: %s", "配置管理 · %d %s · 当前：%s"), len(names), a.unit(len(names), "profile", "个配置"), active)
		}
		i, key, e := a.panel(title, names, index, func(i int) []panelAction {
			var list []panelAction
			add := func(k, en, zh string) { list = append(list, panelAction{k, a.tr(en, zh)}) }
			if i >= 0 {
				add("switch", "Switch", "切换")
				add("rename", "Rename", "重命名")
				add("set-url", "Set URL", "修改地址")
				add("test", "Test", "检测")
				if s.items[i].text("id") != s.active {
					add("remove", "Remove", "删除")
				}
				if s.items[i].text("kind") == "subscription" {
					add("update", "Update", "更新配置")
				}
			}
			add("add", "Add", "添加")
			add("catch", "Capture", "捕获")
			add("snapshot", "Save snapshot", "保存快照")
			for _, item := range s.items {
				if item.text("kind") == "subscription" {
					add("update-all", "Update all", "全部更新")
					break
				}
			}
			return list
		})
		if e != nil || key == "" {
			return e
		}
		index = i
		name := ""
		if i >= 0 {
			name = s.items[i].text("name")
			keep = s.items[i].text("id")
		}
		if key == "refresh" {
			continue
		}
		if key == "select" {
			key = "switch"
		}
		args := []string{key, name}
		v.formRows = []viewLine{{"  " + clean(title), muted}}
		for pos, label := range names {
			if pos >= i-2 && pos <= i+2 {
				tone := ""
				if i == pos {
					tone = highlight
				}
				v.formRows = append(v.formRows, viewLine{"  " + clean(label), tone})
			}
		}
		switch key {
		case "add", "rename", "snapshot":
			label := a.tr("Profile name", "配置名称")
			if key == "rename" {
				label = a.tr("New name", "新配置名称")
			} else if key == "snapshot" {
				label = a.tr("Snapshot name", "快照名称")
			}
			value, e := a.workspaceInput(label)
			if e != nil {
				return e
			}
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if key == "rename" {
				args = append(args, value)
			} else if key == "snapshot" {
				args = []string{"list", "--import-current", value}
			} else {
				args = []string{"add", value}
			}
		case "remove":
			if confirm(a.tr("Remove ", "删除 ")+clean(name)+"?", options{}) != nil {
				continue
			}
		case "update":
			args = profileUpdate(name)
		case "update-all":
			args = []string{"update", "all"}
		case "catch":
			args = []string{"catch"}
		}
		if key == "add" || key == "set-url" {
			if !validName(args[1]) {
				title = a.tr("Invalid name", "配置名称无效")
				continue
			}
			v.masked = true
			url, err := a.workspaceInput(a.tr("HTTPS subscription URL (hidden)", "HTTPS 订阅地址（隐藏输入）"))
			v.masked = false
			if err != nil {
				return err
			}
			if url == "" {
				continue
			}
			if !validURL(url) {
				title = a.tr("Invalid HTTPS subscription URL", "HTTPS 订阅地址无效")
				continue
			}
			args = append(args, "--url", url)
		}
		v.formRows = nil
		if key == "test" {
			args = []string{"test", "--config", name}
		}
		if e = v.execute(args); e != nil {
			title = clean(e.Error())
		} else {
			title = "✓ " + key
		}
		v.refresh()
	}
}

func (a *app) pickerDelay(ctx context.Context, node string) string {
	c, err := a.connect()
	if err == nil {
		defer c.client.CloseIdleConnections()
		rows, err := newDelayRun(ctx).measure(c, options{"node": node, "url": "https://www.gstatic.com/generate_204"})
		if err == nil && len(rows) == 1 && rows[0]["ok"] == true {
			return fmt.Sprint(rows[0]["delay_ms"], " ms")
		}
	}
	return a.tr("Timeout/unavailable", "超时/不可用")
}
