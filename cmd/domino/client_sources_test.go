// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestClientDatabaseSnapshot(t *testing.T) {
	a := newApp(t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(a.home, ".local/share/v2rayN/guiConfigs")
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(os.MkdirAll(dir, 0700))
	dbpath := filepath.Join(dir, "guiNDB.db")
	db, e := sql.Open("sqlite", dbpath)
	check(e)
	defer db.Close()
	_, e = db.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE ProfileItem(IndexId TEXT, ConfigType INTEGER, Address TEXT, Port INTEGER, Remarks TEXT, Password TEXT); INSERT INTO ProfileItem VALUES ('a',10,'example.invalid',80,'First','fixture-secret'),('b',10,'example.invalid',81,'Current','')")
	check(e)
	settings := filepath.Join(dir, "guiNConfig.json")
	check(os.WriteFile(settings, []byte("{\"indexId\":\"b\",\"routing\":\"private-routing\"}"), 0600))
	snapshot := func() map[string]string {
		out := map[string]string{}
		files, e := os.ReadDir(dir)
		check(e)
		for _, f := range files {
			b, e := os.ReadFile(filepath.Join(dir, f.Name()))
			check(e)
			out[f.Name()] = digest(b)
		}
		return out
	}
	before := snapshot()
	if before["guiNDB.db-wal"] == "" {
		t.Fatal("missing WAL")
	}
	found := false
	for _, p := range a.sources() {
		if p == settings {
			t.Fatal("duplicate client")
		}
		if p == dbpath {
			found = true
		}
	}
	if !found {
		t.Fatal("missing database")
	}
	input, e := a.captureInput(dbpath, options{}, true)
	check(e)
	if bytes.Contains(input.raw, []byte("private-routing")) || !strings.Contains(string(input.raw), `"proxies":["Current · 2","First · 1"]`) {
		t.Fatal("incorrect snapshot or selection")
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("modified client state")
	}
}

func TestClientProfileConversion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "guiNConfig.json")
	for _, kind := range []int{1, 3, 4, 5, 6, 7, 8, 10, 11} {
		row := object{"ConfigType": kind, "Port": 443, "Address": "fixture.invalid", "Id": "fixture", "Username": "fixture", "Security": "auto"}
		if kind == 5 {
			row["Network"] = "ws"
			row["TransportExtra"] = object{"Path": "/test", "Host": "fixture.invalid"}
			row["StreamSecurity"] = "tls"
		}
		if kind == 1 {
			row["Network"] = "grpc"
			row["Path"] = "test"
		}
		if e := saveJSON(p, object{"vmess": []object{row}}); e != nil {
			t.Fatal(e)
		}
		b, e := readProfile(p)
		if e != nil {
			t.Fatalf("kind %d: %v", kind, e)
		}
		var doc object
		if e = json.Unmarshal(b, &doc); e != nil {
			t.Fatal(e)
		}
		node := mapping(sequence(doc["proxies"])[0])
		if kind == 5 && (node["tls"] != true || mapping(node["ws-opts"])["path"] != "/test") || kind == 1 && mapping(node["grpc-opts"])["grpc-service-name"] != "test" {
			t.Error("transport lost")
		}
	}
	for k, v := range (object{"configtype": 2, "port": "443", "cert": "secret", "network": "kcp", "protoextra": object{"unsupported": true}, "streamsecurity": "reality", "presocksport": 123}) {
		row := object{"configtype": 5, "port": 443, "address": "example.invalid", "password": "private"}
		row[k] = v
		if _, e := clientNode(row, 1); e != invalidClient {
			t.Errorf("accepted %s", k)
		}
	}
}

func TestFrozenCapture(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("requires disposable Mihomo")
	}
	a := newApp(t.TempDir())
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	path := filepath.Join(a.home, ".config/clash/saved.yaml")
	check(os.MkdirAll(filepath.Dir(path), 0700))
	opts := options{"core": core, "source": path}
	makeInput := func(name, secret string) *capturedSource {
		check(saveJSON(path, object{"mixed-port": 7890, "external-controller": "invalid.invalid:8000", "secret": secret, "proxies": []object{{"name": name, "type": "http", "server": "example.invalid", "port": 80}}, "rules": []string{"MATCH," + name}}))
		input, e := a.captureInput(path, opts, true)
		check(e)
		return input
	}
	first := makeInput("original", "one")
	check(os.Remove(path))
	root := t.TempDir()
	check(a.prepareFrozenBundle(root, runtime.GOOS, runtime.GOARCH, opts, first))
	data, e := os.ReadFile(filepath.Join(root, "data/config.json"))
	check(e)
	if !bytes.Contains(data, []byte("original")) {
		t.Fatal("confirmed data lost")
	}
	save := func(input *capturedSource, want bool) record {
		item, changed, e := a.saveCapture(input, opts)
		check(e)
		if changed != want {
			t.Fatalf("changed=%t", changed)
		}
		return item
	}
	item := save(first, true)
	save(makeInput("original", "two"), false)
	s, e := a.subscriptions()
	check(e)
	s.items[0].put("name", "renamed")
	check(s.save())
	updated := save(makeInput("next", "three"), true)
	if updated.text("name") != "renamed" || updated.text("id") != item.text("id") {
		t.Fatal("lost identity")
	}
	s, e = a.subscriptions()
	check(e)
	s.active = updated.text("id")
	check(saveJSON(filepath.Join(a.data, "subscription.json"), object{"id": s.active, "name": "renamed"}))
	newer := save(makeInput("third", "four"), true)
	if newer.text("id") == s.active {
		t.Fatal("replaced active profile")
	}
	link := filepath.Join(a.home, "link.yaml")
	check(os.Symlink(path, link))
	if _, e = a.captureInput(link, opts, false); e == nil {
		t.Fatal("accepted symlink")
	}
	check(os.MkdirAll(a.data, 0700))
	owned := filepath.Join(a.data, "config.json")
	check(os.WriteFile(owned, data, 0600))
	if _, e = a.captureInput(owned, opts, false); e == nil {
		t.Fatal("accepted managed data")
	}
}

func TestClientProtocolsWithCore(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("requires disposable Mihomo")
	}
	a := newApp(t.TempDir())
	path := filepath.Join(a.home, "guiNConfig.json")
	const id = "123e4567-e89b-12d3-a456-426614174000"
	rows := []object{}
	for _, kind := range []int{1, 3, 4, 5, 6, 7, 8, 10, 11, 5, 5} {
		rows = append(rows, object{"ConfigType": kind, "Port": 443, "Address": "fixture.example.test", "Password": id})
	}
	rows[1]["Security"] = "aes-128-gcm"
	rows[3]["StreamSecurity"] = "reality"
	rows[3]["PublicKey"] = "yD0PzJG_Qh7MRAVWi5CVvKzg5VQMm_fvQMxW4MboX2s"
	rows[3]["Sni"] = "fixture.example.test"
	rows[3]["ProtoExtra"] = object{"Flow": "xtls-rprx-vision"}
	rows[5]["ProtoExtra"] = object{"SalamanderPass": "fixture", "UpMbps": 100, "Ports": "443,8443"}
	rows[6]["Username"] = id
	rows[9]["Network"] = "ws"
	rows[9]["StreamSecurity"] = "tls"
	rows[10]["Network"] = "grpc"
	rows[10]["Path"] = "service"
	if e := saveJSON(path, object{"vmess": rows}); e != nil {
		t.Fatal(e)
	}
	opts := options{"core": core}
	src, e := a.captureInput(path, opts, true)
	if e != nil {
		t.Fatal(e)
	}
	item, changed, e := a.saveCapture(src, opts)
	if e != nil || !changed || string(item["node_count"]) != "11" {
		t.Fatalf("validation failed: %v", e)
	}
}
