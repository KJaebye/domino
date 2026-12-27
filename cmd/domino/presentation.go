// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
	"golang.org/x/term"
	"os"
	"strings"
)

const (
	muted       = "38;2;158;168;181"
	brand       = "1;38;2;105;201;181"
	border      = "38;2;104;113;125"
	promptColor = "1;38;2;88;189;166"
	success     = "38;2;103;197;164"
	warning     = "38;2;212;183;124"
	failure     = "38;2;237;130;116"
	highlight   = "1;38;2;243;255;249;48;2;40;75;71"
)

// Set once at startup in the isolated workspace reader only.
var workspaceColor bool

func colors() bool {
	_, off := os.LookupEnv("NO_COLOR")
	return !off && os.Getenv("TERM") != "dumb" && (workspaceColor || term.IsTerminal(1))
}
func paint(text, code string, enabled bool) string {
	if !enabled || code == "" || text == "" {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}
func style(text, code string) string { return paint(text, code, colors()) }
func heading(title string) string    { return style("Domino", "1;36") + "  ·  " + style(title, "1") }
func commandText(s string) string {
	parts := strings.Split(s, " ")
	for i, p := range parts {
		tone := "1;36"
		if p == "USER@IP" || p == "COMMAND" || strings.HasPrefix(p, "[") {
			tone = "33"
		}
		parts[i] = style(p, tone)
	}
	return strings.Join(parts, " ")
}

// Keep continuation lines under the description, including double-width text.
func wrapDescription(text string, width int) []string {
	if width < 2 {
		return []string{text}
	}
	var rows []string
	for textWidth(text) > width {
		n, last := 0, 0
		for i, r := range text {
			if r == ' ' {
				last = i
			}
			n += cellWidth(r)
			if n > width {
				if last > 0 && last >= i/2 {
					i = last
				}
				rows = append(rows, text[:i])
				text = strings.TrimLeft(text[i:], " ")
				break
			}
		}
	}
	return append(rows, text)
}
func (a *app) overview() error {
	width, _, _ := term.GetSize(1)
	raw, e := assets.ReadFile("assets/overview." + a.tr("en", "zh"))
	if e != nil {
		return e
	}
	for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		switch {
		case i == 0:
			line = heading(strings.TrimPrefix(line, "Domino  ·  "))
		case strings.HasPrefix(line, "  usage: "):
			prefix := "  " + style("usage:", "1") + " "
			for _, part := range wrapDescription(line[9:], width-10) {
				fmt.Println(prefix + commandText(part))
				prefix = "         "
			}
			continue
		case strings.HasPrefix(line, "  domino "):
			left, desc, ok := strings.Cut(line[2:], "  ")
			if ok {
				desc = strings.TrimLeft(desc, " ")
				col := textWidth(line) - textWidth(desc)
				prefix := "  " + commandText(left) + strings.Repeat(" ", col-textWidth(left)-2)
				if width > 10 && width-col < 22 {
					fmt.Println("  " + commandText(left))
					col = 4
					prefix = "    "
				}
				for _, part := range wrapDescription(desc, width-col-1) {
					for _, phrase := range []string{"domino USER@IP deploy", "domino COMMAND -h"} {
						part = strings.ReplaceAll(part, phrase, commandText(phrase))
					}
					fmt.Println(prefix + part)
					prefix = strings.Repeat(" ", col)
				}
				continue
			}
		case line != "":
			line = "  " + style(strings.TrimSpace(line), "1;36")
		}
		fmt.Println(line)
	}
	return nil
}
func printUsage(raw string) {
	for _, line := range strings.Split(strings.Trim(string(raw), "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "usage:"):
			line = strings.Replace(line, "usage:", style("usage:", "1"), 1)
		case strings.HasSuffix(trimmed, ":") && line == trimmed:
			line = style(line, "1;36")
		case strings.HasPrefix(trimmed, "-") || strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     "):
			word, _, _ := strings.Cut(trimmed, " ")
			if word != "" {
				line = strings.Replace(line, word, style(word, "36"), 1)
			}
		}
		fmt.Println(line)
	}
}
func terminalSpacing(args []string) bool {
	if !term.IsTerminal(1) {
		return false
	}
	for _, word := range args {
		switch word {
		case "--json", "--version", "completion", "shell-sync", "shell-summary", "env", "ui", "--output=json", "--output", "--help-json":
			return false
		}
	}
	return true
}
func splitFooter(left, right string, width int, keepRight bool) string {
	space := width - 4
	if space < 1 {
		return ""
	}
	if textWidth(left)+textWidth(right)+2 > space && !keepRight {
		right = ""
	}
	if right == "" {
		return "  " + fitText(left, space)
	}
	right = fitText(right, space)
	left = fitText(left, space-textWidth(right)-2)
	pad := space - textWidth(left) - textWidth(right)
	return "  " + left + strings.Repeat(" ", pad) + right
}
func (a *app) unit(count int, en, zh string) string {
	if count != 1 {
		en += "s"
	}
	return a.tr(en, zh)
}
func logoLine(row int, line string, color bool) string {
	if !color {
		return line
	}
	var out strings.Builder
	last := ""
	for col, r := range []rune(line) {
		code := "49;38;2;76;174;157"
		if r == '▉' {
			code = "38;2;105;201;181;48;2;63;143;130"
			if (row+col)%2 == 1 {
				code = "38;2;96;187;169;48;2;63;143;130"
			}
		}
		if code != last {
			out.WriteString("\033[" + code + "m")
			last = code
		}
		out.WriteRune(r)
	}
	return out.String() + "\033[0m"
}
func (a *app) workspaceHeader(info workspaceInfo, width, height int) []string {
	return a.headerLines(info, width, height, true, colors())
}
func (a *app) headerLines(info workspaceInfo, width, height int, ui, color bool) []string {
	if width <= 0 {
		width = 100
	}
	logo, _ := assets.ReadFile("assets/logo.txt")
	lines := strings.Split(strings.TrimRight(string(logo), "\n"), "\n")
	size := 0
	for _, s := range lines {
		if n := textWidth(s); n > size {
			size = n
		}
	}
	side := width >= size+30 && (!ui || height >= 22)
	stack := width >= size+2 && (!ui || height >= 28)
	dim, good, bad, pending := "38;2;169;178;190", "32", "31", "33"
	if ui {
		dim, good, bad, pending = muted, success, failure, warning
	}
	tone := bad
	if info.online {
		tone = good
	}
	if !info.installed && !info.online || info.pending {
		tone = pending
	}
	mode := map[string]string{"rule": a.tr("Rule", "规则"), "direct": a.tr("Direct", "直连"), "global": a.tr("Global", "全局")}[info.mode]
	name := clean(info.name)
	if !ui && name == "" {
		name = a.tr("Not initialized", "未初始化")
		if info.installed {
			name = a.tr("No linked profile", "未关联配置库")
		}
	}
	meta := clean(info.location)
	if name != "" {
		meta += "  ·  " + name
	}
	if !ui && mode == "" {
		mode = a.tr("Unknown mode", "模式未知")
	}
	if mode != "" {
		meta += "  ·  " + mode
	}
	if info.tun && ui {
		meta += "  ·  TUN"
	}
	status := "● " + info.state
	port := ""
	if info.port > 0 {
		port = fmt.Sprintf("  ·  :%d", info.port)
	}
	title := "Domino  v" + version
	if ui && !side && !stack {
		if width >= 72 {
			meta += port
		}
		return []string{paint(fitText("  "+title, width-1), brand, color), paint(splitFooter(meta, status, width, true), dim, color)}
	}
	status += port
	if info.online && info.counted {
		status += fmt.Sprintf("  ·  %d %s / %d %s", info.nodes, a.unit(info.nodes, "node", "节点"), info.groups, a.unit(info.groups, "group", "组"))
	}
	available := width - 2
	if side {
		available -= size + 4
	}
	rows := []string{title, meta, status}
	for i, s := range rows {
		s = fitText(s, available)
		r := []rune(s)
		n, code := 0, ""
		if i == 0 {
			n, code = 6, "1"
		} else if i == 2 {
			n, code = 1, tone
		}
		if n > len(r) {
			n = len(r)
		}
		rows[i] = paint(string(r[:n]), code, color) + paint(string(r[n:]), dim, color)
		if !side {
			rows[i] = "  " + rows[i]
		}
	}
	if !side && !stack {
		return rows
	}
	for i, s := range lines {
		lines[i] = "  " + logoLine(i, s+strings.Repeat(" ", size-textWidth(s)), color)
		if side && i >= 1 && i <= 3 {
			lines[i] += "    " + rows[i-1]
		}
	}
	if side {
		return lines
	}
	return append(append(lines, ""), rows...)
}
func (a *app) banner(target string) {
	width, _, _ := term.GetSize(1)
	info := a.workspaceInfo(target, false)
	fmt.Println(strings.Join(a.headerLines(info, width, 0, false, colors()), "\n"))
	if !info.online || info.pending {
		next := "domino-install"
		if info.installed {
			next = "domino start"
		}
		if info.pending {
			next = "domino add \"name\""
		}
		fmt.Println("  " + style(a.tr("Suggested next step", "建议下一步"), "2") + "  " + commandText(next))
	}
	fmt.Println()
}

func humanHeader(title, summary, tone string) {
	fmt.Println(heading(title))
	if summary != "" {
		fmt.Println("  " + style(clean(summary), tone))
	}
	fmt.Println()
}
func humanTable(headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for _, row := range append([][]string{headers}, rows...) {
		for i, value := range row {
			if width := textWidth(clean(value)); width > widths[i] {
				widths[i] = width
			}
		}
	}
	for n, row := range append([][]string{headers}, rows...) {
		var line strings.Builder
		for i, value := range row {
			value = clean(value)
			tone := ""
			if n == 0 {
				tone = "2"
			} else if strings.HasPrefix(value, "● ") || strings.HasPrefix(value, "* ") {
				tone = "32"
			}
			line.WriteString("  " + style(value, tone))
			if i < len(row)-1 {
				line.WriteString(strings.Repeat(" ", widths[i]-textWidth(value)))
			}
		}
		fmt.Println(line.String())
	}
}
func humanRows(rows ...[2]string) {
	humanRowsWidth(0, rows...)
}
func humanRowsWidth(width int, rows ...[2]string) {
	for _, row := range rows {
		if n := textWidth(row[0]); n > width {
			width = n
		}
	}
	for _, row := range rows {
		fmt.Println("  " + style(row[0], "2") + strings.Repeat(" ", width-textWidth(row[0])+2) + style(clean(row[1]), "1"))
	}
}
func (a *app) showOption(key, value string, choices []string, saved bool) {
	title, kind, current := a.tr("Proxy mode", "代理模式"), a.tr("Mode", "模式"), a.tr("Current mode", "当前模式")
	if key != "mode" {
		title, kind, current = a.tr("Log level", "日志级别"), a.tr("Level", "级别"), a.tr("Current level", "当前级别")
	}
	labels := map[string]string{"rule": a.tr("Rule mode", "规则模式"), "global": a.tr("Global mode", "全局模式"), "direct": a.tr("Direct mode", "直连模式"), "debug": a.tr("Debug", "调试"), "info": a.tr("Info", "信息"), "warning": a.tr("Warning", "警告"), "error": a.tr("Error", "错误"), "silent": a.tr("Silent", "静默")}
	humanHeader(title, "", "")
	if saved && !a.verbose {
		humanRows([2]string{current, labels[value]})
		return
	}
	var rows [][]string
	for _, choice := range choices {
		mark := "  "
		if choice == value {
			mark = "● "
		}
		rows = append(rows, []string{mark + labels[choice], choice})
	}
	humanTable([]string{kind, a.tr("Value", "值")}, rows)
	if labels[value] == "" {
		humanRows([2]string{current, value})
	}
	if saved {
		humanRows([2]string{a.tr("Saved", "保存"), a.tr("Saved to the profile and retained after restart", "已写入配置，重启后保留")})
	}
}

func (a *app) profileLabel() string {
	if a.view != nil && a.view.info.name != "" {
		return a.view.info.name
	}
	if s, e := a.subscriptions(); e == nil {
		for _, item := range s.items {
			if item.text("id") == s.active {
				return item.text("name")
			}
		}
	}
	return a.tr("No linked profile", "未关联配置库")
}
