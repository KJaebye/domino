// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/term"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const workspacePrompt = "  ❯ "

var errWorkspaceExit = errors.New("workspace closed")

type viewLine struct{ text, tone string }
type workspaceView struct {
	job       *workspaceJob
	app       *app
	target    string
	info      workspaceInfo
	commands  [][3]string
	events    [][]viewLine
	previous  []string
	input     *bufio.Reader
	history   []string
	scroll    int
	rowCount  int
	sample    counters
	speed     [][2]float64
	last      time.Time
	stats     string
	inline    bool
	interrupt time.Time
	question  string
	masked    bool
	formRows  []viewLine
}

// Decode only Domino's text styles. Never replay captured terminal commands.
var terminalSequence = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")

func transcriptLine(s, tone string) []viewLine {
	var spans []viewLine
	appendText := func(part string) {
		if part != "" {
			spans = append(spans, viewLine{clean(part), tone})
		}
	}
	start := 0
	for _, hit := range terminalSequence.FindAllStringIndex(s, -1) {
		appendText(s[start:hit[0]])
		code := s[hit[0]+2 : hit[1]]
		switch code {
		case "0m", "m":
			tone = ""
		case "2m":
			tone = muted
		case "32m":
			tone = success
		case "31m":
			tone = failure
		case "33m":
			tone = warning
		case "1;36m", "36m":
			tone = brand
		case "1m":
			tone = "1"
		}
		start = hit[1]
	}
	appendText(s[start:])
	return spans
}

func (v *workspaceView) add(text, tone string) {
	for _, s := range strings.Split(strings.Trim(text, "\r\n"), "\n") {
		if tone == "" {
			s = strings.TrimPrefix(s, "  ")
		}
		v.events = append(v.events, transcriptLine(s, tone))
	}
	if len(v.events) > 400 {
		v.events = v.events[len(v.events)-400:]
	}
	v.scroll = 0
}

// Wrap printable cells before applying color so each row resets its own styles.
func (v *workspaceView) transcript(width int, color bool) []string {
	var rows []string
	for _, event := range v.events {
		var line strings.Builder
		line.WriteString("  ")
		n := 2
		for _, span := range event {
			start := 0
			for i, r := range span.text {
				if n+cellWidth(r) > width {
					line.WriteString(paint(span.text[start:i], span.tone, color))
					rows = append(rows, line.String())
					line.Reset()
					line.WriteString("  ")
					start, n = i, 2
				}
				n += cellWidth(r)
			}
			line.WriteString(paint(span.text[start:], span.tone, color))
		}
		rows = append(rows, line.String())
	}
	return rows
}
func (v *workspaceView) refresh() {
	v.info = v.app.workspaceInfo(v.target, true)
	v.stats = "↑ —  ↓ —  ·  — " + v.app.tr("connections", "连接")
	if !v.info.online {
		v.last = time.Time{}
		v.speed = nil
		return
	}
	c, e := v.app.connect()
	if e != nil {
		return
	}
	defer c.client.CloseIdleConnections()
	c.client.Timeout = 450 * time.Millisecond
	var curr counters
	if c.request("GET", "/connections", nil, &curr) != nil {
		v.last = time.Time{}
		return
	}
	now := time.Now()
	up, down := "—", "—"
	if !v.last.IsZero() {
		dt := now.Sub(v.last).Seconds()
		sample := [2]float64{rate(curr.UploadTotal, v.sample.UploadTotal, dt), rate(curr.DownloadTotal, v.sample.DownloadTotal, dt)}
		v.speed = append(v.speed, sample)
		if len(v.speed) > 80 {
			v.speed = v.speed[1:]
		}
		up, down = trafficRate(sample[0]), trafficRate(sample[1])
	}
	v.stats = fmt.Sprintf("↑ %s  ↓ %s  ·  %d %s", up, down, len(curr.Connections), v.app.unit(len(curr.Connections), "connection", "连接"))
	v.sample, v.last = curr, now
}

func screenSize() (int, int) {
	w, h, _ := term.GetSize(1)
	if w < 1 {
		w = 80
	}
	if h < 1 {
		h = 24
	}
	return w, h
}
func (v *workspaceView) draw(line string, pos int, extra []viewLine, hint string) int {
	w, h := screenSize()
	if h < 6 || w < 8 {
		return 0
	}
	a := v.app
	color := colors()
	rows := make([]string, h)
	header := a.headerLines(v.info, w, h, true, color)
	top := 1
	for _, s := range header {
		if top >= h-5 {
			break
		}
		rows[top] = s
		top++
	}
	top++
	bottom := h - 5
	if len(extra) > bottom-top {
		if bottom > top {
			extra = extra[:bottom-top]
		} else {
			extra = nil
		}
	}
	start := bottom - len(extra)
	put := func(i int, l viewLine) {
		if i >= 0 && i < h {
			rows[i] = paint(fitText(l.text, w-1), l.tone, color)
		}
	}
	for i, s := range extra {
		put(start+i, s)
	}
	if v.inline && start-top >= 4 {
		monitor := v.monitor(w)
		// Keep room for command output when a small window cannot fit the graphs.
		if len(monitor) > start-top-3 {
			monitor = []viewLine{monitor[2], monitor[3], monitor[4], monitor[len(monitor)-1]}
		}
		for _, s := range monitor {
			if top >= start-2 {
				break
			}
			put(top, s)
			top++
		}
		top++
	}
	wrapped := v.transcript(w-1, color)
	v.rowCount = len(wrapped)
	if v.scroll >= len(wrapped) {
		v.scroll = 0
	}
	end := len(wrapped) - v.scroll
	from := 0
	if end > start-top {
		from = end - (start - top)
	}
	if from < 0 {
		from = 0
	}
	for i := from; i < end && top < start; i++ {
		rows[top] = wrapped[i]
		top++
	}
	bar := paint(strings.Repeat("─", w), border, color)
	rows[h-4], rows[h-2] = bar, bar
	left, right := v.stats, a.tr("/ Command", "/ 命令")
	if v.info.notice != "" {
		left, right = v.info.notice, left
	}
	if hint != "" {
		left, right = hint, a.tr("Type to filter", "输入筛选")
	}
	rows[h-1] = paint(splitFooter(left, right, w, false), muted, color)
	before := line[:pos]
	for textWidth(before) > w-6 {
		_, n := utf8.DecodeRuneInString(before)
		before = before[n:]
	}
	rows[h-3] = paint(workspacePrompt, promptColor, color) + fitText(before+line[pos:], w-5)
	var b strings.Builder
	b.WriteString("\033[?25l")
	for i, s := range rows {
		if len(v.previous) == h && v.previous[i] == s {
			continue
		}
		fmt.Fprintf(&b, "\033[%d;1H\033[2K%s", i+1, s)
	}
	fmt.Fprintf(&b, "\033[%d;%dH\033[?25h", h-2, 5+textWidth(before))
	fmt.Print(b.String())
	v.previous = rows
	return start + 1
}

func (v *workspaceView) suggestions(line string) [][3]string {
	if !strings.HasPrefix(line, "/") || strings.ContainsAny(line, " \t") {
		return nil
	}
	var list [][3]string
	for _, cmd := range v.commands {
		if strings.HasPrefix(cmd[0], line) {
			list = append(list, cmd)
		}
	}
	return list
}
func (v *workspaceView) readLine() (string, error) {
	state, e := term.MakeRaw(0)
	if e != nil {
		return "", e
	}
	defer term.Restore(0, state)
	line, draft := "", ""
	pos, idx, choice := 0, len(v.history), -1
	next := time.Now().Add(2 * time.Second)
	dirty := true
	lastW, lastH := screenSize()
	for {
		if v.collectJob() {
			dirty = true
		}
		w, h := screenSize()
		if w != lastW || h != lastH {
			dirty = true
			lastW, lastH = w, h
			v.previous = nil
		}
		if time.Now().After(next) {
			v.refresh()
			next = time.Now().Add(2 * time.Second)
			dirty = true
		}
		suggestions := v.suggestions(line)
		if v.question != "" {
			suggestions = nil
		}
		if dirty {
			var extra []viewLine
			first := 0
			if choice >= 8 {
				first = choice - 7
			}
			for i := first; i < len(suggestions) && i < first+8; i++ {
				cmd := suggestions[i]
				tone := "38;2;220;228;235;48;2;37;43;50"
				if choice == i {
					tone = highlight
				}
				extra = append(extra, viewLine{fmt.Sprintf("    %-15s %s", cmd[0], v.app.tr(cmd[1], cmd[2])), tone})
			}
			if v.question != "" {
				extra = append(v.formRows, viewLine{"  " + v.question, brand})
			}
			if v.masked {
				shown := strings.Repeat("•", utf8.RuneCountInString(line))
				v.draw(shown, len("•")*utf8.RuneCountInString(line[:pos]), extra, "")
			} else {
				v.draw(line, pos, extra, "")
			}
			dirty = false
		}
		ready, err := inputReady(v.input)
		if err != nil {
			return "", err
		}
		if !ready {
			continue
		}
		k, err := panelKey(v.input)
		if err != nil {
			return "", err
		}
		dirty = true
		if v.question != "" {
			switch k {
			case "\x03", "\x1b":
				return "", nil
			case "\t", "\x1b[A", "\x1bOA", "\x1b[B", "\x1bOB":
				continue
			}
		}
		switch k {
		case "\x04":
			return "", io.EOF
		case "\x03":
			if v.job != nil {
				v.job.interrupt()
				continue
			}
			if line != "" {
				line = ""
				pos = 0
			} else if time.Since(v.interrupt) < 1500*time.Millisecond {
				return "", io.EOF
			} else {
				v.interrupt = time.Now()
				v.add(v.app.tr("Press Ctrl+C again to exit. The proxy service will keep running.", "再次按 Ctrl+C 退出，代理服务会继续运行。"), muted)
			}
		case "\x0c":
			v.events = nil
			v.scroll = 0
		case "\x1b[15~":
			v.refresh()
		case "\x1b[5~":
			if v.scroll+6 < v.rowCount {
				v.scroll += 6
			}
		case "\x1b[6~":
			v.scroll -= 6
			if v.scroll < 0 {
				v.scroll = 0
			}
		case "\x1b":
			if line != "" {
				line = ""
				pos = 0
			} else {
				v.previous = nil
				v.inline = false
			}
		case "\r", "\n":
			if choice >= 0 && choice < len(suggestions) {
				line = suggestions[choice][0]
			}
			if v.question == "" && strings.TrimSpace(line) != "" && !sensitiveLine(line) {
				v.history = append(v.history, line)
			}
			return line, nil
		case "\x01", "\x1b[H", "\x1bOH":
			pos = 0
		case "\x05", "\x1b[F", "\x1bOF":
			pos = len(line)
		case "\x1b[D", "\x1bOD":
			_, n := utf8.DecodeLastRuneInString(line[:pos])
			pos -= n
		case "\x1b[C", "\x1bOC":
			_, n := utf8.DecodeRuneInString(line[pos:])
			pos += n
		case "\x7f", "\b":
			_, n := utf8.DecodeLastRuneInString(line[:pos])
			line = line[:pos-n] + line[pos:]
			pos -= n
		case "\x1b[3~":
			_, n := utf8.DecodeRuneInString(line[pos:])
			line = line[:pos] + line[pos+n:]
		case "\x15":
			line = line[pos:]
			pos = 0
		case "\x0b":
			line = line[:pos]
		case "\t":
			if len(suggestions) > 1 {
				choice = (choice + 1) % len(suggestions)
				continue
			}
			if value, p, ok := v.app.completeWorkspace(line, pos, '\t'); ok {
				line, pos = value, p
			}
		case "\x1b[A", "\x1bOA", "\x1b[B", "\x1bOB":
			up := strings.HasSuffix(k, "A")
			if len(suggestions) > 1 {
				if up {
					choice--
					if choice < 0 {
						choice = len(suggestions) - 1
					}
				} else {
					choice = (choice + 1) % len(suggestions)
				}
				continue
			}
			if idx == len(v.history) {
				draft = line
			}
			if up && idx > 0 {
				idx--
			} else if !up && idx < len(v.history) {
				idx++
			}
			if idx < len(v.history) {
				line = v.history[idx]
			} else {
				line = draft
			}
			pos = len(line)
		default:
			if r, n := utf8.DecodeRuneInString(k); n == len(k) && unicode.IsPrint(r) && len(line) < 16384 {
				line = line[:pos] + k + line[pos:]
				pos += len(k)
			}
		}
		choice = -1
	}
}
func sensitiveLine(line string) bool {
	return strings.Contains(line, "://") || strings.Contains(line, "--url") || strings.Contains(line, "--controller")
}

// Collect non-interactive command output while the editor is suspended.
// Interactive commands retain the real terminal for confirmations and secrets.
func (v *workspaceView) execute(args []string) error {
	foreground := false
	switch args[0] {
	case "traffic", "catch", "add", "set-url", "remove", "uninstall", "start", "restart", "stop", "tun", "proxy":
		foreground = true
		if (args[0] == "add" || args[0] == "set-url") && len(args) == 4 && args[2] == "--url" {
			foreground = false
		}
		if len(args) > 1 && (args[0] == "tun" && args[1] == "status" || args[0] == "uninstall" && args[1] == "--dry-run" || args[0] == "proxy" && args[1] == "status") {
			foreground = false
		}
	}
	if foreground {
		if args[0] == "traffic" {
			v.inline = false
		}
		v.leave()
		defer v.enter()
		err := v.app.runLocal(args)
		if err == nil {
			v.add("✓ "+args[0], brand)
		}
		return err
	}
	// Do not terminate a settings commit halfway through on Ctrl+C.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	r, w, e := os.Pipe()
	if e != nil {
		return e
	}
	done := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(io.LimitReader(r, 1<<20)); io.Copy(io.Discard, r); r.Close(); done <- b }()
	old := os.Stdout
	func() { os.Stdout = w; defer func() { os.Stdout = old; w.Close() }(); e = v.app.runLocal(args) }()
	text := strings.Trim(string(<-done), "\r\n")
	if text != "" {
		v.add(text, "")
	}
	return e
}
func (v *workspaceView) enter() {
	_, h := screenSize()
	fmt.Print(strings.Repeat("\r\n", h), "\033[H")
	v.previous = nil
}

// Leave a static transcript in scrollback without the picker, cursor or footer.
func (v *workspaceView) leave() {
	inline := v.inline

	v.inline = false
	v.scroll = 0
	v.draw("", 0, nil, "")
	_, h := screenSize()
	row := h - 4
	if row < 1 {
		row = 1
	}
	for row > 1 && row-2 < len(v.previous) && strings.TrimSpace(v.previous[row-2]) == "" {
		row--
	}
	fmt.Printf("\033[%d;1H\033[J\033[?25h\r\n", row)
	v.inline = inline
	v.previous = nil
}
func (a *app) ui(target string) error {
	if !term.IsTerminal(0) || !term.IsTerminal(1) || os.Getenv("TERM") == "dumb" {
		return a.help(nil)
	}
	v := &workspaceView{app: a, target: target, input: bufio.NewReader(os.Stdin)}
	data, e := assets.ReadFile("assets/workspace.json")
	if e != nil {
		return e
	}
	if e = json.Unmarshal(data, &v.commands); e != nil {
		return e
	}
	a.view = v
	defer func() { a.view = nil }()
	v.refresh()
	v.enter()
	defer v.leave()
	defer v.stopJob()
	for {
		line, e := v.readLine()
		v.previous = nil
		if errors.Is(e, io.EOF) {
			return nil
		}
		if e != nil {
			return e
		}
		words, e := workspaceArgs(line)
		if e != nil {
			v.add(a.tr("Unknown command. Enter /help for available actions.", "未知命令，输入 /help 查看可用操作。"), failure)
			continue
		}
		if len(words) == 0 {
			continue
		}
		if !sensitiveLine(line) {
			if len(v.events) > 0 && len(v.events[len(v.events)-1]) > 0 {
				v.add("", "")
			}
			v.add("❯ "+line, "1;38;2;120;180;237")
		}
		switch words[0] {
		case "exit":
			return nil
		case "clear":
			v.events = nil
			v.scroll = 0
			continue
		case "refresh":
			v.refresh()
			v.add(a.tr("Status and traffic refresh requested.", "已请求刷新状态和流量。"), muted)
			continue
		case "help":
			for _, cmd := range v.commands {
				v.add(fmt.Sprintf("%-14s %s", cmd[0], a.tr(cmd[1], cmd[2])), "36")
			}
			v.add(a.tr("Enter a command to open its picker, use ↑↓ to navigate and Enter to confirm. Arguments are also accepted as shortcuts.", "直接输入命令并回车进入选择面板，↑↓ 选择、Enter 确认，也可输入参数作为快捷操作。"), muted)
			v.add(a.tr("/shell manages terminal proxy policy only. Existing shell integration synchronizes the parent shell after exit.", "/shell 只管理终端代理策略。UI 不修改父 shell，退出后由已加载的 shell 集成同步。"), muted)
			v.add(a.tr("Type to filter, ↑↓ to navigate, Enter to confirm, Ctrl+T to test latency. Ctrl+C interrupts a command or clears input.", "面板中输入筛选，↑↓ 导航，Enter 确认，Ctrl+T 测速。Ctrl+C 中断命令或清空输入。"), muted)
			continue
		}
		v.collectJob()
		if v.job != nil && !(len(words) == 2 && words[0] == "traffic" && words[1] == "--inline") {
			v.add(a.tr("Command running. Ctrl+C to interrupt.", "命令正在执行，按 Ctrl+C 中断。"), warning)
			continue
		}
		words, e = a.workspaceActions(words)
		if e == nil && len(words) > 0 {
			if len(words) == 2 && words[0] == "traffic" && words[1] == "--inline" {
				v.inline = !v.inline
				v.speed = nil
				v.last = time.Time{}
				v.refresh()
				continue
			}
			v.add(a.tr("Running ", "正在执行 ")+words[0]+"…", warning)
			if workspaceRead(words[0]) {
				if err := v.startJob(words); err != nil {
					v.add(err.Error(), failure)
				}
				continue
			}
			v.draw("", 0, nil, "")
			v.events = v.events[:len(v.events)-1]
			e = v.execute(words)
			v.previous = nil
			v.refresh()
		}
		if errors.Is(e, errWorkspaceExit) {
			return nil
		}
		if e != nil {
			v.add(e.Error(), failure)
		}
	}
}
