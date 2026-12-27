// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"io"
	"math"
	"os"
	"time"
)

type counters struct {
	UploadTotal, DownloadTotal uint64
	Connections                []json.RawMessage
	Memory                     *uint64
}

func rate(now, before uint64, elapsed float64) float64 {
	if now < before {
		return 0
	}
	return float64(now-before) / elapsed
}

func (a *app) traffic(args []string) error {
	flags := flag.NewFlagSet("traffic", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	full := flags.Bool("full", false, "")
	interval := flags.Float64("interval", 1, "")
	count := flags.Int("count", 0, "")
	watch := flags.Bool("watch", false, "")
	machine := flags.Bool("json", false, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 || math.IsNaN(*interval) || *interval < 0.2 || *interval > 60 || *count < 0 {
		return errUsage
	}
	interactive := term.IsTerminal(0) && term.IsTerminal(1) && !*machine && os.Getenv("TERM") != "dumb"
	if *full && !interactive {
		return errUsage
	}

	if interactive {
		*watch = true
		old, err := term.MakeRaw(0)
		if err != nil {
			return err
		}
		defer term.Restore(0, old)
		if *full {
			fmt.Print("\033[?1049h")
			defer fmt.Print("\033[?1049l")
		}
		defer fmt.Print("\r\n")

		// Read in the sampling loop so interactive sessions retain ownership of stdin.
	}
	c, err := a.connect()
	if err != nil {
		return err
	}
	defer c.client.CloseIdleConnections()
	var previous counters
	if err = c.request("GET", "/connections", nil, &previous); err != nil {
		return err
	}
	before := time.Now()
	v := workspaceView{app: a, sample: previous, last: before}
	lines := 0
	draw := func() {
		width, height := screenSize()
		if *full {
			fmt.Print("\033[H")
		} else if lines > 1 {
			fmt.Printf("\033[%dA", lines-1)
		}
		rows := v.monitorRows(width, *interval, false)
		if len(rows) >= height && height > 2 {
			rows = append(rows[:height-2], rows[len(rows)-1])
		}
		for i, row := range rows {
			if i > 0 {
				fmt.Print("\r\n")
			}
			fmt.Print("\r\033[2K" + style(fitText(row.text, width-1), row.tone))
		}
		lines = len(rows)
	}
	if interactive {
		draw()
	}
	for i := 1; ; i++ {
		delay := time.Duration(*interval * float64(time.Second))
		if interactive {
			stop, err := waitKey(delay)
			if err != nil || stop {
				return err
			}
		} else {
			time.Sleep(delay)
		}
		var current counters
		if err = c.request("GET", "/connections", nil, &current); err != nil {
			return err
		}
		now := time.Now()
		elapsed := now.Sub(before).Seconds()
		up := rate(current.UploadTotal, previous.UploadTotal, elapsed)
		down := rate(current.DownloadTotal, previous.DownloadTotal, elapsed)
		if *machine {
			result := object{"upload_bytes_per_second": up, "download_bytes_per_second": down, "upload_total": current.UploadTotal, "download_total": current.DownloadTotal, "connections": len(current.Connections), "memory": current.Memory}
			if err = json.NewEncoder(os.Stdout).Encode(result); err != nil {
				return err
			}
		} else {
			if interactive {
				v.sample = current
				v.speed = append(v.speed, [2]float64{up, down})
				if len(v.speed) > 80 {
					v.speed = v.speed[1:]
				}
				draw()
			} else {
				humanHeader(a.tr("Traffic", "流量"), a.tr("Only traffic through Domino", "仅统计经过 Domino 的流量"), "32")
				fmt.Printf("  ↑ %s  ↓ %s  %d %s\n", trafficRate(up), trafficRate(down), len(current.Connections), a.unit(len(current.Connections), "connection", "连接"))
			}
		}
		if !*watch || i == *count {
			return nil
		}
		previous, before = current, now
	}
}

func waitKey(delay time.Duration) (bool, error) {
	deadline := time.Now().Add(delay)
	for time.Now().Before(deadline) {
		fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(time.Until(deadline).Milliseconds())+1)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false, err
		}
		var b [1]byte
		if _, err = os.Stdin.Read(b[:]); err != nil {
			return true, err
		}
		switch b[0] {
		case 3, 27, 'q', 'Q':
			return true, nil
		}
	}
	return false, nil
}
