// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"fmt"
	"golang.org/x/term"
	"math"
	"strings"
	"time"
)

func trafficRate(bytes float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for bytes >= 1024 && i < len(units)-1 {
		bytes /= 1024
		i++
	}
	if bytes > 0 && bytes < 0.1 {
		return "<0.1 " + units[i] + "/s"
	}
	return fmt.Sprintf("%.1f %s/s", bytes, units[i])
}

func (a *app) workspaceTraffic(ctx context.Context, editor *term.Terminal, inline bool, notice string) {
	interval := 2 * time.Second
	if inline {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var c *controller
	defer func() {
		if c != nil {
			c.client.CloseIdleConnections()
		}
	}()
	var previous counters
	var before time.Time
	var history [][2]float64
	for {
		if c == nil {
			c, _ = a.connect()
			if c != nil {
				c.ctx = ctx
				c.client.Timeout = time.Second
			}
		}
		var current counters
		var label string
		if c == nil || c.request("GET", "/connections", nil, &current) != nil {
			if c != nil {
				c.client.CloseIdleConnections()
				c = nil
			}
			before = time.Time{}
			history = nil
			label = a.tr("Traffic unavailable · retrying", "流量不可用 · 正在重试")
		} else {
			now := time.Now()
			if before.IsZero() {
				label = a.tr("Sampling", "采样中")
			} else {
				elapsed := now.Sub(before).Seconds()
				up, down := rate(current.UploadTotal, previous.UploadTotal, elapsed), rate(current.DownloadTotal, previous.DownloadTotal, elapsed)
				label = fmt.Sprintf("↑ %s  ↓ %s", trafficRate(up), trafficRate(down))
				history = append(history, [2]float64{up, down})
				if len(history) > 80 {
					history = history[1:]
				}
			}
			label += fmt.Sprintf("  %d %s", len(current.Connections), a.tr("connections", "连接"))
			before, previous = now, current
		}
		if ctx.Err() != nil {
			return
		}
		width, _, _ := term.GetSize(1)
		if notice != "" {
			label += " · " + notice
		}
		if width > 0 {
			label = fitText(label, width-textWidth(workspacePrompt)-14)
		}
		editor.SetPrompt(label + "  ·  " + workspacePrompt)
		var frame []byte
		if inline {
			frame = trafficFrame(current, history, width, !before.IsZero())
		}
		if _, e := editor.Write(frame); e != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Terminal.Write clears the prompt and redraws the unfinished line after
// these three reserved rows. Keep each row short enough to avoid scrolling.
func trafficFrame(sample counters, history [][2]float64, width int, online bool) []byte {
	if width < 2 {
		return nil
	}
	var frame strings.Builder
	frame.WriteString("\033[3A")
	text := ""
	if online {
		text = fmt.Sprintf("↑ %d B   ↓ %d B", sample.UploadTotal, sample.DownloadTotal)
		if sample.Memory != nil {
			text += fmt.Sprintf("   RAM %.1f MiB", float64(*sample.Memory)/(1<<20))
		}
		text += "   [Esc]"
	}
	row := func(line string) {
		label := []rune(line)
		if len(label) >= width {
			label = label[:width-1]
		}
		frame.WriteString("\033[2K" + string(label) + "\033[1E")
	}
	row(text)
	for i, arrow := range []string{"↑", "↓"} {
		if len(history) == 0 {
			row("")
			continue
		}
		peak := 0.0
		for _, pair := range history {
			peak = math.Max(peak, pair[i])
		}
		title := fmt.Sprintf("%s %s  ", arrow, trafficRate(peak))
		start := len(history) - width + len([]rune(title)) + 2
		if start < 0 {
			start = 0
		}
		for j := start; j < len(history); j++ {
			level := 0
			if peak > 0 {
				level = int(math.Ceil(history[j][i] / peak * 8))
			}
			title += string([]rune(" ▁▂▃▄▅▆▇█")[level])
		}
		row(title)
	}
	return []byte(frame.String())
}
