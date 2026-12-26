// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"flag"
	"fmt"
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
	interval := flags.Float64("interval", 1, "")
	count := flags.Int("count", 0, "")
	watch := flags.Bool("watch", false, "")
	machine := flags.Bool("json", false, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 || math.IsNaN(*interval) || *interval < 0.2 || *interval > 60 || *count < 0 {
		return legacy
	}
	if info, err := os.Stdout.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 && !*machine {
		return legacy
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
	for i := 1; ; i++ {
		time.Sleep(time.Duration(*interval * float64(time.Second)))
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
			fmt.Printf("↑ %.1f KiB/s  ↓ %.1f KiB/s  %d %s\n", up/1024, down/1024, len(current.Connections), a.tr("connections", "连接"))
		}
		if !*watch || i == *count {
			return nil
		}
		previous, before = current, now
	}
}
