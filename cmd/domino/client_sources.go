// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

var invalidClient = errors.New("unsupported or unreadable v2rayN profile")

func v2rayFile(path string) bool {
	name := filepath.Base(path)
	return name == "guiNConfig.json" || name == "guiNDB.db"
}
func (a *app) xdg(key, fallback string) string {
	if dir := os.Getenv(key); filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(a.home, fallback)
}
func (a *app) clashDir(dir string) bool {
	return dir == filepath.Join(a.home, ".config/clash") || dir == filepath.Join(a.xdg("XDG_CONFIG_HOME", ".config"), "clash")
}
func (a *app) clientFiles() []string {
	var paths []string
	clash := filepath.Join(a.xdg("XDG_CONFIG_HOME", ".config"), "clash")
	for _, dir := range []string{filepath.Join(a.home, ".config/clash"), clash} {
		if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
			continue
		}
		items, _ := os.ReadDir(dir)
		for _, item := range items {
			switch strings.ToLower(filepath.Ext(item.Name())) {
			case ".yaml", ".yml":
				if item.Type().IsRegular() {
					paths = append(paths, filepath.Join(dir, item.Name()))
				}
			}
		}
	}
	for _, base := range []string{filepath.Join(a.home, "Library/Application Support/v2rayN"), filepath.Join(a.xdg("XDG_DATA_HOME", ".local/share"), "v2rayN"), filepath.Join(a.xdg("XDG_CONFIG_HOME", ".config"), "v2rayN"), filepath.Join(a.home, "v2rayN"), filepath.Join(a.home, "Applications/v2rayN.app/Contents/MacOS"), "/Applications/v2rayN.app/Contents/MacOS", "/opt/v2rayN"} {
		dir := filepath.Join(base, "guiConfigs")
		if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
			continue
		}
		for _, name := range []string{"guiNDB.db", "guiNConfig.json"} {
			path := filepath.Join(dir, name)
			if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
				paths = append(paths, path)
				break
			}
		}
	}
	return paths
}

func readClient(path string, limit int64) ([]byte, error) {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, invalidClient
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, invalidClient
	}
	defer f.Close()
	if current, e := f.Stat(); e != nil || !os.SameFile(info, current) {
		return nil, invalidClient
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) > limit {
		return nil, invalidClient
	}
	return data, nil
}

// Work only on a private snapshot. Even a read-only SQLite connection can
// create a shared-memory file alongside an active WAL.
func databaseRows(path string) ([]object, error) {
	dir, e := os.MkdirTemp("", "domino-client-")
	if e != nil {
		return nil, invalidClient
	}
	defer os.RemoveAll(dir)
	target := filepath.Join(dir, "client.db")
	files := []string{"", "-wal"}
	before := map[string]os.FileInfo{}
	for _, suffix := range files {
		info, e := os.Lstat(path + suffix)
		if suffix != "" && os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, invalidClient
		}
		before[suffix] = info
	}
	for suffix := range before {
		data, e := readClient(path+suffix, 64<<20)
		if e != nil || os.WriteFile(target+suffix, data, 0600) != nil {
			return nil, invalidClient
		}
	}
	for _, suffix := range files {
		old := before[suffix]
		now, e := os.Lstat(path + suffix)
		if old == nil && os.IsNotExist(e) {
			continue
		}
		if old == nil || e != nil || !os.SameFile(old, now) || old.Size() != now.Size() || old.ModTime() != now.ModTime() {
			return nil, invalidClient
		}
	}
	db, e := sql.Open("sqlite", target)
	if e != nil {
		return nil, invalidClient
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, e = db.Exec("PRAGMA query_only=ON; PRAGMA trusted_schema=OFF"); e != nil {
		return nil, invalidClient
	}
	var kind string
	if db.QueryRow("SELECT type FROM sqlite_master WHERE name='ProfileItem' COLLATE NOCASE").Scan(&kind) != nil || kind != "table" {
		return nil, invalidClient
	}
	result, e := db.Query("SELECT * FROM ProfileItem ORDER BY IndexId LIMIT 5001")
	if e != nil {
		return nil, invalidClient
	}
	defer result.Close()
	columns, e := result.Columns()
	if e != nil {
		return nil, invalidClient
	}
	var rows []object
	for result.Next() {
		values := make([]any, len(columns))
		args := make([]any, len(columns))
		for i := range values {
			args[i] = &values[i]
		}
		if result.Scan(args...) != nil {
			return nil, invalidClient
		}
		row := object{}
		for i, k := range columns {
			row[strings.ToLower(k)] = values[i]
		}
		rows = append(rows, row)
	}
	if result.Err() != nil {
		return nil, invalidClient
	}
	return rows, nil
}

func clientFields(v any) (object, error) {
	if v == nil || v == "" {
		return object{}, nil
	}
	if s, ok := v.(string); ok {
		decoder := json.NewDecoder(strings.NewReader(s))
		decoder.UseNumber()
		if decoder.Decode(&v) != nil || decoder.Decode(new(any)) != io.EOF {
			return nil, invalidClient
		}
	}
	if mapping(v) == nil {
		return nil, invalidClient
	}
	out := object{}
	for k, val := range mapping(v) {
		out[strings.ToLower(k)] = val
	}
	return out, nil
}
func readProfile(path string) ([]byte, error) {
	if !v2rayFile(path) {
		return os.ReadFile(path)
	}
	settings := filepath.Join(filepath.Dir(path), "guiNConfig.json")
	config := object{}
	if _, e := os.Lstat(settings); !os.IsNotExist(e) || settings == path {
		data, e := readClient(settings, 16<<20)
		if e != nil {
			return nil, e
		}
		config, e = clientFields(string(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
		if e != nil {
			return nil, e
		}
	}
	var rows []object
	if filepath.Base(path) == "guiNDB.db" {
		var e error
		rows, e = databaseRows(path)
		if e != nil {
			return nil, e
		}
	} else {
		for _, v := range sequence(config["vmess"]) {
			if mapping(v) == nil {
				return nil, invalidClient
			}
			row, e := clientFields(v)
			if e != nil {
				return nil, e
			}
			rows = append(rows, row)
		}
	}
	if len(rows) < 1 || len(rows) > 5000 {
		return nil, invalidClient
	}
	nodes := []object{}
	names := []string{}
	selected := -1
	for i, row := range rows {
		node, e := clientNode(row, i+1)
		if e != nil {
			return nil, e
		}
		nodes = append(nodes, node)
		names = append(names, str(node["name"]))
		if selected < 0 && str(config["indexid"]) != "" && str(config["indexid"]) == str(row["indexid"]) {
			selected = i
		}
	}
	if selected > 0 {
		name := names[selected]
		copy(names[1:], names[:selected])
		names[0] = name
	}
	return json.Marshal(object{"mode": "rule", "proxies": nodes, "proxy-groups": []object{{"name": "v2rayN", "type": "select", "proxies": names}}, "rules": []string{"MATCH,v2rayN"}})
}

func clientInt(v any) int {
	switch v.(type) {
	case int64, json.Number, int:
		n, _ := strconv.Atoi(fmt.Sprint(v))
		return n
	}
	return 0
}
func clientSet(v any) bool {
	switch v {
	case nil, false, "", int64(0), 0, json.Number("0"):
		return false
	}
	return true
}
func clientNode(row object, n int) (object, error) {
	kind := map[int]string{1: "vmess", 3: "ss", 4: "socks5", 5: "vless", 6: "trojan", 7: "hysteria2", 8: "tuic", 10: "http", 11: "anytls"}[clientInt(row["configtype"])]
	port := clientInt(row["port"])
	if kind == "" || port < 1 || port > 65535 || str(row["address"]) == "" {
		return nil, invalidClient
	}
	for _, k := range strings.Fields("cert certsha echconfiglist verifypeercertbyname finalmask mldsa65verify presocksport") {
		if clientSet(row[k]) {
			return nil, invalidClient
		}
	}
	extra, e := clientFields(row["protoextra"])
	if e != nil {
		return nil, e
	}
	transport, e := clientFields(row["transportextra"])
	if e != nil {
		return nil, e
	}
	for k, v := range extra {
		switch k {
		case "alterid", "vmesssecurity", "ssmethod", "flow", "vlessencryption", "salamanderpass", "upmbps", "downmbps", "ports", "hopinterval", "congestioncontrol":
		default:
			if clientSet(v) {
				return nil, invalidClient
			}
		}
	}
	first := func(values ...any) string {
		for _, v := range values {
			if s := str(v); s != "" {
				return s
			}
		}
		return ""
	}
	name := first(row["remarks"], "节点")
	if strings.Contains(name, "://") || utf8.RuneCountInString(name) > 160 || strings.IndexFunc(name, func(c rune) bool { return c < 32 || c == 127 }) >= 0 {
		name = "节点"
	}
	node := object{"name": fmt.Sprintf("%s · %d", name, n), "type": kind, "server": row["address"], "port": port}
	pass := first(row["password"], row["id"])
	if pass == "" && kind != "http" && kind != "socks5" {
		return nil, invalidClient
	}
	uuid := kind == "vmess" || kind == "vless"
	put := func(k string, v any) {
		if clientSet(v) {
			node[k] = v
		}
	}
	switch kind {
	case "vmess":
		node["uuid"] = pass
		node["cipher"] = first(extra["vmesssecurity"], row["security"], "auto")
		id := extra["alterid"]
		if !clientSet(id) {
			id = row["alterid"]
		}
		alter := 0
		if clientSet(id) {
			alter, e = strconv.Atoi(fmt.Sprint(id))
			if e != nil {
				return nil, invalidClient
			}
		}
		node["alterId"] = alter
	case "vless":
		if first(extra["vlessencryption"], "none") != "none" {
			return nil, invalidClient
		}
		node["uuid"] = pass
		put("flow", first(extra["flow"], row["flow"]))
	case "ss":
		cipher := first(extra["ssmethod"], row["security"])
		if cipher == "" {
			return nil, invalidClient
		}
		node["cipher"] = cipher
		node["password"] = pass
	default:
		put("password", pass)
		if kind == "tuic" {
			if str(row["username"]) == "" {
				return nil, invalidClient
			}
			node["uuid"] = row["username"]
			put("congestion-controller", extra["congestioncontrol"])
		} else {
			put("username", row["username"])
		}
	}
	security := str(row["streamsecurity"])
	switch security {
	case "", "none", "tls":
	case "reality":
		if kind != "vless" || str(row["publickey"]) == "" {
			return nil, invalidClient
		}
		node["reality-opts"] = object{"public-key": row["publickey"], "short-id": str(row["shortid"])}
	default:
		return nil, invalidClient
	}
	if kind == "ss" && security != "" && security != "none" || kind == "trojan" && security == "none" {
		return nil, invalidClient
	}
	if security == "tls" || security == "reality" || kind == "trojan" || kind == "hysteria2" || kind == "tuic" || kind == "anytls" {
		if uuid || kind == "socks5" || kind == "http" {
			node["tls"] = true
		}
		insecure := fmt.Sprint(row["allowinsecure"])
		node["skip-cert-verify"] = insecure == "1" || strings.EqualFold(insecure, "true")
		if uuid {
			put("servername", row["sni"])
		} else {
			put("sni", row["sni"])
		}
		if uuid || kind == "trojan" {
			put("client-fingerprint", row["fingerprint"])
		}
		if s := str(row["alpn"]); s != "" {
			node["alpn"] = strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == ' ' })
		}
	}
	network := first(row["network"], "tcp")
	switch network {
	case "tcp", "raw":
		if first(transport["rawheadertype"], row["headertype"], "none") != "none" {
			return nil, invalidClient
		}
	case "ws", "grpc":
		if !uuid && kind != "trojan" {
			return nil, invalidClient
		}
		node["network"] = network
		if network == "ws" {
			path := first(transport["path"], row["path"], "/")
			if strings.Contains(path, "?ed=") || strings.Contains(path, "&ed=") {
				return nil, invalidClient
			}
			opts := object{"path": path}
			if host := first(transport["host"], row["requesthost"]); host != "" {
				opts["headers"] = object{"Host": host}
			}
			node["ws-opts"] = opts
		} else {
			mode := first(transport["grpcmode"], row["headertype"], "none")
			if mode != "none" && mode != "gun" || clientSet(transport["grpcauthority"]) || clientSet(row["requesthost"]) {
				return nil, invalidClient
			}
			node["grpc-opts"] = object{"grpc-service-name": first(transport["grpcservicename"], row["path"])}
		}
	default:
		return nil, invalidClient
	}
	if kind == "hysteria2" {
		if clientSet(extra["salamanderpass"]) {
			node["obfs"] = "salamander"
			node["obfs-password"] = extra["salamanderpass"]
		}
		for k, target := range map[string]string{"upmbps": "up", "downmbps": "down", "ports": "ports", "hopinterval": "hop-interval"} {
			put(target, extra[k])
		}
	}
	return node, nil
}
