// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTunPolicy(t *testing.T) {
	a := newApp(t.TempDir())
	path := filepath.Join(filepath.Dir(a.data), "tun-policy.json")
	if p, e := readTunPolicy(path); e != nil || p.Enabled || p.Stack != "mixed" || !reflect.DeepEqual(p.Exclude, defaultExcludes) {
		t.Fatal(p, e)
	}
	good := `{"version":1,"enabled":false,"stack":"mixed","exclude":["192.168.1.2/24","192.168.1.0/24","fd00::1","10.0.0.1"]}`
	if err := save(path, []byte(good)); err != nil {
		t.Fatal(err)
	}
	p, e := readTunPolicy(path)
	if e != nil || strings.Join(p.Exclude, ",") != "192.168.1.0/24,fd00::1/128,10.0.0.1/32" {
		t.Fatal(p, e)
	}
	for _, bad := range []string{"null", "{}", strings.Replace(good, "false", "null", 1), strings.Replace(good, "mixed", "auto", 1), strings.Replace(good, `"version":1`, `"version":true`, 1), strings.Replace(good, "192.168.1.2/24", "::/0", 1), strings.Replace(good, "10.0.0.1", "0.0.0.0/0", 1), strings.Replace(good, "{", `{"other":1,`, 1)} {
		if err := save(path, []byte(bad)); err != nil {
			t.Fatal(err)
		}
		if _, err := readTunPolicy(path); err == nil {
			t.Fatal("invalid TUN policy accepted")
		}
		if _, err := a.tunSummary(); err == nil {
			t.Fatal("invalid policy reported as valid")
		}
	}
	if _, err := tunExclusions(strings.Fields(strings.Repeat("10.0.0.0/8 ", 129))); err == nil {
		t.Fatal("unbounded exclusions")
	}
}

func TestTunDNS(t *testing.T) {
	got := resolverAddresses([]string{"127.0.0.53", "::1", "::", "0.0.0.0", "ff02::1", "224.0.0.1", "bad", "fe80::1%en0", "192.168.1.1", "fe80::1%en0", "2001:db8::1"})
	if strings.Join(got, ",") != "[fe80::1%en0],192.168.1.1,[2001:db8::1]" {
		t.Fatal(got)
	}
	if applyTun(object{}, tunPolicy{Enabled: true}, nil) == nil {
		t.Fatal("TUN without upstream DNS")
	}
}

func TestTunCoreValidation(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("set DOMINO_TEST_CORE to check TUN configuration")
	}
	for _, stack := range []string{"mixed", "gvisor", "system"} {
		t.Run(stack, func(t *testing.T) {
			cfg := object{"mode": "rule", "ipv6": true, "rules": []string{"MATCH,DIRECT"}, "proxy-groups": []object{{"type": "select", "name": "pick", "proxies": []string{"DIRECT", "REJECT"}}}}
			for _, enabled := range []bool{true, false} {
				if err := applyTun(cfg, tunPolicy{1, enabled, stack, defaultExcludes}, resolverAddresses([]string{"192.0.2.1", "2001:db8::1"})); err != nil {
					t.Fatal(err)
				}
				if mapping(cfg["tun"])["enable"] != enabled || cfg["mode"] != "rule" || cfg["rules"] == nil || cfg["proxy-groups"] == nil || (cfg["sniffer"] != nil) != enabled {
					t.Fatal("lost profile or incorrect TUN state")
				}
				data, err := json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err = validateWithCore(core, t.TempDir(), data); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTunTransition(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		active, failStart, failRecovery bool
		want, problem                   string
	}{
		{"stopped", false, false, false, "prepare=true", ""},
		{"active", true, false, false, "stop prepare=true start=true", ""},
		{"rollback", true, true, false, "stop prepare=true start=true stop prepare=false start=false", "rolled back"},
		{"failed recovery", true, true, true, "stop prepare=true start=true stop prepare=false start=false", "recovery incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			policy, config := filepath.Join(dir, "tun-policy.json"), filepath.Join(dir, "config.json")
			if err := save(config, []byte("old")); err != nil {
				t.Fatal(err)
			}
			var calls []string
			stop := func() error { calls = append(calls, "stop"); return nil }
			prepare := func(on bool) error { calls = append(calls, fmt.Sprint("prepare=", on)); return nil }
			start := func(on bool) error {
				calls = append(calls, fmt.Sprint("start=", on))
				if on && tc.failStart || !on && tc.failRecovery {
					return errors.New("test failure")
				}
				return nil
			}
			err := applyTunTransition(tc.active, false, true, changes{config: []byte("new"), policy: []byte("{}")}, changes{config: []byte("old"), policy: nil}, stop, prepare, start)
			if (err == nil) != (tc.problem == "") || err != nil && !strings.Contains(err.Error(), tc.problem) || strings.Join(calls, " ") != tc.want {
				t.Fatal(calls, err)
			}
			data, e := os.ReadFile(config)
			if e != nil || (string(data) == "old") != tc.failStart {
				t.Fatal(string(data), e)
			}
			if _, e = os.Stat(policy); os.IsNotExist(e) != tc.failStart {
				t.Fatal("wrong policy state")
			}
		})
	}
}

func TestSelectionReadback(t *testing.T) {
	for _, value := range []string{"A", "B"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.EscapedPath() {
			case "GET /proxies":
				fmt.Fprint(w, `{"proxies":{"group name":{"type":"Selector","all":["A","B"],"now":"A"}}}`)
			case "PUT /proxies/group%20name":
				w.WriteHeader(204)
			case "GET /proxies/group%20name":
				fmt.Fprintf(w, `{"now":%q}`, value)
			default:
				t.Error("unexpected controller request")
				w.WriteHeader(404)
			}
		}))
		c := controller{Address: strings.TrimPrefix(server.URL, "http://"), client: server.Client()}
		err := c.restoreSelections(map[string]string{"group name": "B"})
		server.Close()
		if (err == nil) != (value == "B") {
			t.Fatal(value, err)
		}
	}
}

func TestTunTableConflicts(t *testing.T) {
	idx := os.Getuid() % 10000
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{"[]", true}, {`[{"priority":32766,"table":"main"}]`, true}, {"null", false}, {"bad", false},
		{fmt.Sprintf(`[{"table":%d}]`, 20000+idx), false}, {fmt.Sprintf(`[{"table":"%d"}]`, 20000+idx), false},
		{fmt.Sprintf(`[{"priority":%d}]`, 10020+idx), false},
	} {
		queries := 0
		err := checkTunTables(func(name string, args ...string) (string, bool) {
			queries++
			if name != "ip" {
				t.Fatal(name)
			}
			if queries == 4 {
				return tc.body, true
			}
			return "[]", true
		})
		if queries != 4 || (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}

func TestTunBackup(t *testing.T) {
	a := newApp(t.TempDir())
	dir, err := a.backupTun([]byte("profile"), []byte("policy"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"config.json": "profile", "tun-policy.json": "policy"} {
		path := filepath.Join(dir, name)
		if data, e := os.ReadFile(path); e != nil || string(data) != want {
			t.Fatal(name, e)
		}
		if info, e := os.Stat(path); e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("private backup expected")
		}
	}
	if _, e := os.Stat(filepath.Join(dir, "files.json")); !os.IsNotExist(e) {
		t.Fatal("TUN backup visible to ordinary rollback")
	}
}

func TestTunReadback(t *testing.T) {
	for _, tc := range []struct {
		enabled, present bool
		routes           int
		mode             string
		ok               bool
	}{
		{true, true, 1, "disabled", true}, {true, true, 1, "auto", false}, {true, false, 1, "disabled", false}, {true, true, 0, "disabled", false},
		{false, true, 0, "", false}, {false, false, 1, "", false}, {false, false, 0, "", true},
	} {
		interfaces := func() ([]net.Interface, error) {
			if tc.present {
				return []net.Interface{{Name: tunDevice()}}, nil
			}
			return nil, nil
		}
		routes := func(name string) (int, error) {
			if name != tunDevice() {
				t.Fatal(name)
			}
			return tc.routes, nil
		}
		inspect := func(name string, args ...string) (string, bool) {
			if name != "ip" || !strings.Contains(strings.Join(args, " "), "show") {
				t.Fatal("unexpected mutation")
			}
			return "[]", true
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !tc.enabled || r.Method != "GET" || r.URL.Path != "/configs" {
				t.Error("unexpected controller call")
			}
			fmt.Fprintf(w, `{"tun":{"enable":true,"dns-mode":%q}}`, tc.mode)
		}))
		c := controller{Address: strings.TrimPrefix(server.URL, "http://"), client: server.Client()}
		err := verifyTunState(tc.enabled, &c, interfaces, routes, inspect)
		server.Close()
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
