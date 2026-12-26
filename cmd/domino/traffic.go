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
	history := make([][2]float64, 0, 80)
	for i := 1; ; i++ {
		delay := time.Duration(*interval * float64(time.Second))
		if interactive {
			stop, err := waitKey(delay)
			if err != nil || stop {
				return err
			}
			if *full {
				fmt.Print("\033[H\033[2J")
			} else {
				if i > 1 {
					fmt.Print("\033[3A")
				}
				fmt.Print("\r\033[K")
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
			fmt.Printf("↑ %.1f KiB/s  ↓ %.1f KiB/s  %d %s", up/1024, down/1024, len(current.Connections), a.tr("connections", "连接"))
			if interactive {
				fmt.Print("  [q]")
			} else {
				fmt.Println()
			}
			if interactive {
				width, _, _ := term.GetSize(1)
				if width < 15 {
					width = 40
				}
				if width > 84 {
					width = 84
				}
				history = append(history, [2]float64{up, down})
				if len(history) > width-5 {
					history = history[len(history)-width+5:]
				}
				fmt.Printf("\r\n\033[K↑ %d B   ↓ %d B", current.UploadTotal, current.DownloadTotal)
				for col, label := range []string{"↑", "↓"} {
					peak := 1.0
					for _, pair := range history {
						peak = math.Max(peak, pair[col])
					}
					fmt.Print("\r\n\033[K", label, "  ")
					for _, pair := range history {
						fmt.Print(string([]rune(" ▁▂▃▄▅▆▇█")[int(math.Round(8*pair[col]/peak))]))
					}
				}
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
