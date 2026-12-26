// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"fmt"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"os"
	"strings"
	"unicode/utf8"
)

type panelAction struct{ key, label string }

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
func (a *app) panel(title string, items []string, selected int, buttons func(int) []panelAction) (int, string, error) {
	state, err := term.MakeRaw(0)
	if err != nil {
		return 0, "", err
	}
	defer term.Restore(0, state)
	fmt.Print("\033[?1049h\033[?25l\033[?1000h\033[?1006h")
	defer fmt.Print("\033[?1006l\033[?1000l\033[?25h\033[?1049l")
	reader := bufio.NewReader(os.Stdin)
	action := -1
	query := ""
	for {
		width, height, _ := term.GetSize(1)
		if width < 20 {
			width = 80
		}
		if height < 8 {
			height = 20
		}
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
		first := selected - height + 8
		if first < 0 {
			first = 0
		}
		fmt.Print("\033[H\033[2J\033[1;36m  Domino  ·  ", fitText(clean(title), width-15), "\033[0m   / ", fitText(clean(query), width-textWidth(title)-15), "\r\n\r\n")
		y := 3
		for i := first; i < len(matches) && y < height-4; i++ {
			label := fitText(clean(items[matches[i]]), width-6)
			if i == selected {
				fmt.Print("\033[7m › ")
			} else {
				fmt.Print("   ")
			}
			fmt.Printf("%s \033[0m\r\n", string(label))
			y++
		}
		fmt.Print("\r\n")
		y++
		x := 1
		type hit struct{ x, y, end, index int }
		var hits []hit
		for i, item := range actions {
			length := textWidth(item.label) + 4
			if x+length > width {
				fmt.Print("\r\n")
				x = 1
				y++
			}
			hits = append(hits, hit{x, y, x + length, i})
			if action == i {
				fmt.Print("\033[7m")
			}
			fmt.Print(" [", item.label, "] \033[0m")
			x += length
		}
		fmt.Print("\r\n\033[2m ↑↓  Tab  ←→  Enter  F5  Esc\033[0m")
		k, e := panelKey(reader)
		if e != nil {
			return 0, "", e
		}
		if strings.HasPrefix(k, "\033[<") {
			var b, col, row int
			if strings.HasSuffix(k, "m") || func() bool { _, e := fmt.Sscanf(k, "\033[<%d;%d;%dM", &b, &col, &row); return e != nil }() {
				continue
			}
			if b == 64 {
				k = "\033[A"
			} else if b == 65 {
				k = "\033[B"
			} else if b == 0 {
				for _, h := range hits {
					if h.y == row && col >= h.x && col < h.end {
						return current, actions[h.index].key, nil
					}
				}
				if row >= 3 && row < y-1 && first+row-3 < len(matches) {
					selected = first + row - 3
					action = -1
				}
				continue
			}
		}
		switch k {
		case "\x04":
			return -1, "", errWorkspaceExit
		case "\x14":
			if current >= 0 {
				return current, "test", nil
			}
		case "\x03", "\x1b":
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
func (a *app) configPanel() error {
	index := 0
	title := a.tr("Profiles", "配置管理")
	for {
		s, e := a.subscriptions()
		if e != nil {
			return e
		}
		var names []string
		for _, item := range s.items {
			mark := "  "
			if item.text("id") == s.active {
				mark = "● "
			}
			names = append(names, mark+item.text("name"))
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
			add("catch", "Catch", "捕获")
			add("snapshot", "Snapshot", "保存快照")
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
		}
		if key == "refresh" {
			continue
		}
		if key == "select" {
			key = "switch"
		}
		args := []string{key, name}
		switch key {
		case "add", "rename", "snapshot":
			fmt.Print(a.tr("Name › ", "名称 › "))
			value, e := bufio.NewReader(os.Stdin).ReadString('\n')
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
		case "update-all":
			args = []string{"update", "all"}
		case "catch":
			args = []string{"catch"}
		}
		if key == "test" {
			args = []string{"test", "--config", name}
		}
		if e = a.runLocal(args); e != nil {
			title = clean(e.Error())
		} else {
			title = "✓ " + key
		}
		if key == "test" {
			fmt.Print(a.tr("Press Enter", "按回车返回"))
			bufio.NewReader(os.Stdin).ReadString('\n')
		}
	}
}
