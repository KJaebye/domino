// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

func (a *app) redactor() (func(string) string, error) {
	var secrets []string
	var collect func(any, string)
	collect = func(value any, key string) {
		switch v := value.(type) {
		case map[string]any:
			for k, child := range v {
				collect(child, strings.ToLower(k))
			}
		case []any:
			for _, child := range v {
				collect(child, key)
			}
		case string:
			switch key {
			case "secret", "password", "token", "private-key", "uuid", "authorization":
				if len(v) >= 4 {
					secrets = append(secrets, v)
				}
			case "url", "subscription":
				if v != "" {
					secrets = append(secrets, v)
				}
				if u, err := url.Parse(v); err == nil {
					for _, values := range u.Query() {
						for _, part := range values {
							if len(part) >= 4 {
								secrets = append(secrets, part)
							}
						}
					}
				}
			}
		}
	}
	for _, path := range []string{filepath.Join(a.data, "config.json"), filepath.Join(a.prefs, "subscriptions/index.json")} {
		var obj any
		if err := read(path, &obj); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		collect(obj, "")
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	urls := regexp.MustCompile(`(?i)\b(?:https?|ss|ssr|vmess|vless|trojan|hysteria2?)://[^\s"<>]+`)
	credentials := regexp.MustCompile(`(?i)((?:password|secret|token|authorization|uuid)["\s]*[:=]["\s]*)[^\s",;]+`)
	return func(line string) string {
		for _, secret := range secrets {
			line = strings.ReplaceAll(line, secret, "[redacted]")
		}
		line = urls.ReplaceAllString(line, "[redacted-url]")
		line = credentials.ReplaceAllString(line, "$1[redacted]")
		chars := []rune(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) || r == '\t' {
				return r
			}
			return -1
		}, line))
		if len(chars) > 4096 {
			chars = chars[:4096]
		}
		return string(chars)
	}, nil
}
func (a *app) logData(p object) (object, error) {
	limit := 100
	if n, ok := p["lines"].(float64); ok {
		limit = int(n)
	}
	if limit < 1 || limit > 10000 {
		return nil, errUsage
	}
	redact, err := a.redactor()
	if err != nil {
		return nil, err
	}
	raw := ""
	truncated := false
	if runtime.GOOS == "darwin" {
		file, err := os.Open(filepath.Join(a.home, "Library/Logs/domino/mihomo.log"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err == nil {
			defer file.Close()
			info, err := file.Stat()
			if err != nil {
				return nil, err
			}
			if info.Size() > 1<<20 {
				if _, err = file.Seek(-(1 << 20), io.SeekEnd); err != nil {
					return nil, err
				}
				truncated = true
			}
			b, err := io.ReadAll(io.LimitReader(file, 1<<20))
			if err != nil {
				return nil, err
			}
			raw = string(b)
		}
	} else {
		var ok bool
		raw, ok = query("journalctl", "-u", a.service().label, "-n", strconv.Itoa(limit), "--no-pager", "--output=json")
		if !ok {
			return nil, os.ErrPermission
		}
		if len(raw) > 1<<20 {
			truncated = true
			raw = raw[len(raw)-(1<<20):]
		}
	}
	if truncated {
		_, raw, _ = strings.Cut(raw, "\n")
	}
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	rows := []object{}
	for _, line := range lines {
		if line == "" {
			continue
		}
		row := object{}
		if runtime.GOOS == "linux" {
			var fields object
			if json.Unmarshal([]byte(line), &fields) != nil {
				return nil, errUsage
			}
			row["timestamp_us"] = fields["__REALTIME_TIMESTAMP"]
			line = str(fields["MESSAGE"])
		}
		row["message"] = redact(line)
		rows = append(rows, row)
	}
	return object{"lines": rows, "limit": limit, "truncated": truncated}, nil
}

func (a *app) streamLogs(privileged, batch bool, program string, args ...string) error {
	redact, e := a.redactor()
	if e != nil {
		return e
	}
	if privileged && os.Geteuid() != 0 {
		args = append([]string{program}, args...)
		if batch {
			args = append([]string{"-n"}, args...)
		}
		program = "sudo"
	}
	cmd := exec.Command(program, args...)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	if e = cmd.Start(); e != nil {
		return e
	}
	scan := bufio.NewScanner(pipe)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		fmt.Println(redact(scan.Text()))
	}
	if e = scan.Err(); e != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return e
	}
	return cmd.Wait()
}
