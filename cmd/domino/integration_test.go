// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestCoreConfigTransactions(t *testing.T) {
	core := os.Getenv("DOMINO_TEST_CORE")
	if core == "" {
		t.Skip("set DOMINO_TEST_CORE to test a disposable Mihomo")
	}
	a := newApp(t.TempDir())
	root := filepath.Dir(a.data)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.MkdirAll(a.data, 0700))
	check(os.Symlink(core, filepath.Join(root, "mihomo")))
	api := freePort(t)
	proxyPort := freePort(t)
	for proxyPort == api {
		proxyPort = freePort(t)
	}
	cfg := object{"external-controller": fmt.Sprintf("127.0.0.1:%d", api), "mixed-port": proxyPort, "allow-lan": false, "secret": "test-controller", "rules": []string{"MATCH,DIRECT"}, "mode": "rule"}
	check(saveJSON(filepath.Join(a.data, "config.json"), cfg))
	proc := exec.Command(core, "-d", a.data, "-f", filepath.Join(a.data, "config.json"))
	proc.Env = append(os.Environ(), "HOME="+a.home)
	check(proc.Start())
	defer func() { proc.Process.Kill(); proc.Wait() }()
	check(a.ready())
	check(a.run([]string{"rules", "add", "DOMAIN,test.invalid,DIRECT"}))
	custom, err := a.customRules()
	check(err)
	if len(custom) != 1 {
		t.Fatal("rule not saved")
	}
	if a.run([]string{"rules", "add", "INVALID,test.invalid,NONE"}) == nil {
		t.Fatal("invalid rule accepted")
	}
	custom, err = a.customRules()
	check(err)
	if len(custom) != 1 {
		t.Fatal("invalid rule changed configuration")
	}
	check(a.run([]string{"rules", "remove", custom[0]}))
	s, err := a.subscriptions()
	check(err)
	item := record{}
	id, err := token()
	check(err)
	item.put("name", "local")
	item.put("id", id)
	item.put("kind", "snapshot")
	s.items = append(s.items, item)
	// Keep both delay probes and source detection inside the test fixture.
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer stub.Close()
	profile := []byte(fmt.Sprintf("hosts: {proxy.invalid: 127.0.0.1}\nproxies:\n  - {name: demo, type: http, server: proxy.invalid, port: %d}\nproxy-groups:\n  - {name: pick, type: select, proxies: [DIRECT, demo]}\nrules: [\"MATCH,REJECT\"]\n", stub.Listener.Addr().(*net.TCPAddr).Port))
	check(a.prepareProfile(s, item, "test.yaml", profile))
	check(s.save())
	check(a.run([]string{"switch", "local"}))
	check(a.run([]string{"select", "demo", "--group", "pick"}))
	c, err := a.connect()
	check(err)
	defer c.client.CloseIdleConnections()
	c.client.Timeout = 2 * time.Second
	selections, err := c.selections()
	check(err)
	if selections["pick"] != "demo" {
		t.Fatal("selection mismatch")
	}
	check(a.run([]string{"mode", "--set", "direct"}))
	check(a.run([]string{"mode", "--set", "rule"}))
	check(a.run([]string{"log", "error"}))
	check(a.run([]string{"traffic", "--json", "--interval", "0.2"}))
	if os.Getenv("DOMINO_TEST_CLI") != "" {
		cli := isolatedCLI(t)
		cli.home = a.home
		cli.json(`{"rule":"INVALID,example.invalid,NONE"}`, 3, "--input", "-", "--dry-run", "call", "rules.add")
		cli.json(`{"rule":"DOMAIN,example.invalid,DIRECT"}`, 0, "--input", "-", "--dry-run", "call", "rules.add")
		original, e := a.customRules()
		if e != nil || len(original) != 0 {
			t.Fatal("dry run changed rules")
		}
		cases := []struct{ op, input string }{
			{"capabilities", "{}"}, {"status.get", `{"check_exit":false}`}, {"source.list", "{}"}, {"source.inspect", "{}"}, {"nodes.list", "{}"}, {"configs.list", "{}"}, {"mode.get", "{}"}, {"log-level.get", "{}"}, {"connections.list", "{}"}, {"traffic.sample", `{"interval":0.2}`}, {"rules.list", "{}"}, {"providers.list", "{}"}, {"delay.summary", `{"timeout":200}`}, {"delay.test", `{"node":"demo","timeout":200}`}, {"shell.status", "{}"}, {"tun.status", "{}"}, {"configs.add", `{"name":"another","url":"https://example.invalid/demo"}`}, {"configs.rename", `{"name":"another","new_name":"renamed"}`}, {"configs.set-url", `{"name":"renamed","url":"https://example.invalid/changed"}`}, {"configs.remove", `{"name":"renamed"}`}, {"configs.update_all", "{}"}, {"nodes.select", `{"group":"pick","node":"DIRECT"}`}, {"mode.set", `{"value":"rule"}`}, {"log-level.set", `{"value":"warning"}`}, {"shell.on", "{}"}, {"shell.off", "{}"}, {"operations.list", "{}"},
		}
		spec := protocolInfo()
		for _, tc := range cases {
			t.Run(tc.op, func(t *testing.T) {
				cli.t = t
				doc := cli.json(tc.input, 0, "--output=json", "--input", "-", "call", tc.op)
				raw, err := json.Marshal(spec.Operations[tc.op]["result"])
				if err != nil {
					t.Fatal(err)
				}
				schema, err := jsonschema.CompileString("result.json", string(raw))
				if err != nil {
					t.Fatal(err)
				}
				if err = schema.Validate(doc["data"]); err != nil {
					t.Fatalf("response schema: %#v", err)
				}
			})
		}
	}
	check(a.run([]string{"rollback"}))
	s, err = a.subscriptions()
	check(err)
	if s.active != "" {
		t.Fatal("rollback failed")
	}
}

func TestPrivateLaunchAgent(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("DOMINO_TEST_LAUNCHD") != "1" {
		t.Skip("requires an isolated launchd job on macOS")
	}
	cli := isolatedCLI(t)
	a := newApp(cli.home)
	root := filepath.Dir(a.data)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	const fixtureID = appID + ".test"
	check(buildMacApp(root, fixtureID))
	check(copyFile(os.Getenv("DOMINO_TEST_CORE"), filepath.Join(root, "mihomo"), 0700))
	api := freePort(t)
	port := freePort(t)
	for api == port {
		port = freePort(t)
	}
	cfg := object{"external-controller": fmt.Sprintf("127.0.0.1:%d", api), "mixed-port": port, "secret": "local-fixture", "rules": []string{"MATCH,DIRECT"}}
	config := filepath.Join(a.data, "config.json")
	check(saveJSON(config, cfg))
	id, e := token()
	check(e)
	label := "io.github.kjaebye.domino.test." + id
	s := service{domain: fmt.Sprintf("gui/%d", os.Getuid()), label: label, path: filepath.Join(root, label+".plist")}
	spec := launchSpec(s, root, config, filepath.Join(root, "fixture.log"))
	spec["AssociatedBundleIdentifiers"] = []string{fixtureID}
	check(plist(s.path, spec))
	check(s.owned())
	target := os.Getenv("DOMINO_TEST_LAN_URL")
	if target != "" || os.Getenv("DOMINO_TEST_LAN_IP") != "" {
		appPath := filepath.Join(root, "Domino.app")
		check(exec.Command(registerTool, "-f", appPath).Run())
		defer func() { check(exec.Command(registerTool, "-u", appPath).Run()) }()
	}
	if addr := os.Getenv("DOMINO_TEST_LAN_IP"); addr != "" {
		if target != "" {
			t.Fatal("set only one LAN target")
		}
		target = privateFixture(t, addr, id)
	}
	if target == "" {
		// Even offline, require successful forwarding before and after restart.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/"+id {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		target = server.URL + "/" + id
	}
	// Compare native, standalone core and both LaunchAgent starts
	// with the same client, without inheriting proxy settings or curlrc.
	via := fmt.Sprintf("http://127.0.0.1:%d", port)
	status := ""
	request := func(stage, proxy string) (string, error) {
		start := time.Now()
		b, e := exec.Command("/usr/bin/curl", "-q", "--silent", "--output", "/dev/null", "--write-out", "%{http_code}", "--max-time", "8", "--noproxy", "", "--proxy", proxy, "--url", target).Output()
		t.Logf("%s HTTP %s (%s), curl error %v", stage, b, time.Since(start).Round(time.Millisecond), e)
		return string(b), e
	}

	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		t.Fatal("invalid test URL")
	}
	status, e = request("native", "")
	check(e)
	if len(status) != 3 || status[0] < '2' || status[0] > '3' {
		t.Fatalf("native HTTP %s", status)
	}
	func() {
		child := exec.Command(filepath.Join(root, "mihomo"), "-d", a.data, "-f", config)
		check(child.Start())
		defer func() { child.Process.Kill(); child.Wait() }()
		check(a.ready())
		got, e := request("standalone", via)
		if e != nil || got != status {
			t.Errorf("standalone core HTTP %s, native %s", got, status)
			if os.Getenv("DOMINO_TEST_LAN_IP") != "" {
				_, _ = request("direct control after failure", "")
			}
		}
	}()

	for i := 0; i < 2; i++ {
		func() {
			check(exec.Command("/bin/launchctl", "bootstrap", s.domain, s.path).Run())
			defer func() { check(s.change("stop", false)) }()
			check(a.ready())
			if active, _ := s.state(); !active {
				t.Fatal("not running")
			}
			got, e := request(fmt.Sprintf("launch %d", i+1), via)
			if e != nil || got != status {
				t.Errorf("launch cycle %d: HTTP %s, native %s", i+1, got, status)
				if os.Getenv("DOMINO_TEST_LAN_IP") != "" {
					_, _ = request("direct control after failure", "")
				}
			}
		}()
		if active, _ := s.state(); active {
			t.Fatal("still running")
		}
	}
}
