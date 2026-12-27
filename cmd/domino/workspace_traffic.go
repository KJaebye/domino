// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"fmt"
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

func humanBytes(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return strings.TrimSuffix(trafficRate(float64(n)), "/s")
}
func (v *workspaceView) monitor(w int) []viewLine { return v.monitorRows(w, 2, true) }
func (v *workspaceView) monitorRows(w int, interval float64, inline bool) []viewLine {
	a := v.app
	var rows []viewLine
	row := func(s, tone string) { rows = append(rows, viewLine{"  " + s, tone}) }
	row(a.tr("Domino · Traffic monitor", "Domino · 流量监控"), "1")
	row(fmt.Sprintf(a.tr("Only traffic through Domino · refresh every %gs · ", "仅统计经过 Domino 的流量 · 每 %g 秒刷新 · "), interval)+time.Now().Format("15:04:05"), muted)
	rates := [2]string{"—", "—"}
	up, down, mem, connections := "—", "—", "—", "—"
	if v.last.IsZero() {
		row(a.tr("Controller unavailable, retrying…", "控制接口不可用，正在重试…"), failure)
	} else {
		up, down = humanBytes(v.sample.UploadTotal), humanBytes(v.sample.DownloadTotal)
		connections = fmt.Sprint(len(v.sample.Connections))
		if v.sample.Memory != nil && *v.sample.Memory > 0 {
			mem = humanBytes(*v.sample.Memory)
		}
		if len(v.speed) > 0 {
			row(a.tr("Monitoring live", "实时监控中"), muted)
			for i, n := range v.speed[len(v.speed)-1] {
				rates[i] = trafficRate(n)
			}
		} else {
			row(a.tr("Sampling rates…", "正在采样速率…"), muted)
		}
	}
	pad := func(label string, width int) string {
		if n := width - textWidth(label); n > 0 {
			return label + strings.Repeat(" ", n)
		}
		return label
	}
	labelWidth := a.tr("Active connections", "活跃连接")
	field := func(label, value string) string { return pad(label, textWidth(labelWidth)+2) + value }
	row(field(a.tr("↑ Upload", "↑ 上传"), rates[0]), success)
	row(field(a.tr("↓ Download", "↓ 下载"), rates[1]), brand)
	left := []string{field(a.tr("Total upload", "累计上传"), up), field(labelWidth, connections)}
	right := []string{field(a.tr("Total download", "累计下载"), down), field(a.tr("Core memory", "内核内存"), mem)}
	column := textWidth(labelWidth) + 17
	if w >= column*2+3 {
		for i := range left {
			row(pad(left[i], column)+right[i], "")
		}
	} else {
		for i := range left {
			row(left[i], "")
			row(right[i], "")
		}
	}
	for i, label := range []string{a.tr("Upload", "上传"), a.tr("Download", "下载")} {
		peak := 0.0
		for _, pair := range v.speed {
			peak = math.Max(peak, pair[i])
		}
		graph := ""
		for _, pair := range v.speed {
			n := 0
			if peak > 0 {
				n = int(math.Ceil(pair[i] / peak * 8))
			}
			graph += string([]rune(" ▁▂▃▄▅▆▇█")[n])
		}
		value := "—"
		if len(v.speed) > 0 {
			value = trafficRate(peak)
		}
		row(label+a.tr(" trend · peak ", "近期趋势 · 峰值 ")+value, muted)
		if w > 6 && len([]rune(graph)) > w-6 {
			graph = string([]rune(graph)[len([]rune(graph))-w+6:])
		}
		row(graph, []string{success, brand}[i])
	}
	if inline {
		row(a.tr("Esc or /traffic to close", "按 Esc 或输入 /traffic 关闭面板"), muted)
	} else {
		row(a.tr("q / Esc / Ctrl+C to exit · totals since core startup", "q / Esc / Ctrl+C 退出 · 累计值自内核启动计数"), muted)
	}
	return rows
}
