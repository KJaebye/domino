// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentCompatibility(t *testing.T) {
	c := isolatedCLI(t)
	for _, tc := range []struct {
		args   string
		status int
		code   string
	}{
		{"source list", 2, "INVALID_ARGUMENT"}, {"clients list", 2, "INVALID_ARGUMENT"}, {"subs list", 2, "INVALID_ARGUMENT"}, {"log-level log", 2, "INVALID_ARGUMENT"},
		{"configs add test", 2, "MISSING_ARGUMENT"}, {"configs --add=test", 2, "MISSING_ARGUMENT"},
		{"--dry-run list", 2, "INVALID_ARGUMENT"}, {"--request-id abc status", 2, "INVALID_ARGUMENT"},
		{"call missing.operation", 3, "UNSUPPORTED_OPERATION"}, {"nodes", 3, "NOT_INSTALLED"},
		{"shell stop", 2, "INVALID_ARGUMENT"}, {"tun status --stack mixed", 2, "INVALID_ARGUMENT"},
		{"connections --all --close thing", 2, "INVALID_ARGUMENT"}, {"log debug --set silent", 2, "INVALID_ARGUMENT"},
		{"--dry-run=no shell on", 2, "INVALID_ARGUMENT"}, {"--protocol-version 2 status", 2, "UNSUPPORTED_PROTOCOL"},
	} {
		args := append([]string{"--output=json"}, strings.Fields(tc.args)...)
		doc := c.json("", tc.status, args...)
		if mapping(doc["error"])["code"] != tc.code || doc["effect"] != "none" || doc["changed"] != false {
			t.Errorf("%s: %v", tc.args, doc["error"])
		}
	}
	if files, e := os.ReadDir(c.home); e != nil || len(files) > 0 {
		t.Fatal("invalid operation mutated state")
	}
	for _, name := range []string{"source", "clients", "subs", "log-level"} {
		c.invoke("", 1, name, "list")
	}
	doc := c.json("", 0, "--output=json", "capabilities")
	for _, name := range sequence(mapping(doc["data"])["operations"]) {
		op := mapping(name)
		if op["write"] == true && op["dry_run_result"] == nil {
			t.Error("missing dry run contract", op["operation"])
		}
	}
}

func TestAgentShellPreview(t *testing.T) {
	c := isolatedCLI(t)
	a := newApp(c.home)
	root := filepath.Dir(a.data)
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	config := filepath.Join(a.data, "config.json")
	policy := filepath.Join(root, "shell-policy.json")
	check(saveJSON(config, object{"mixed-port": true}))
	check(save(filepath.Join(root, "mihomo"), nil))
	for _, flags := range [][]string{{"--dry-run"}, {}} {
		args := append([]string{"--output=json"}, flags...)
		doc := c.json("", 3, append(args, "shell", "on")...)
		if mapping(doc["error"])["code"] != "SHELL_POLICY_INVALID" {
			t.Fatal(doc)
		}
	}
	check(saveJSON(config, object{"mixed-port": 17890}))
	plan := c.json("", 0, "--output=json", "--dry-run", "shell", "on")
	p := mapping(plan["data"])
	if p["policy_only"] != true || p["would_change"] != true || p["current_shell_applied"] != false {
		t.Fatal(plan)
	}
	if _, e := os.Stat(policy); !os.IsNotExist(e) {
		t.Fatal("preview wrote policy")
	}
	conflict := c.json("", 6, "--output=json", "--if-revision", strings.Repeat("0", 64), "shell", "on")
	if mapping(conflict["error"])["code"] != "REVISION_CONFLICT" {
		t.Fatal(conflict)
	}
	enabled := c.json("", 0, "--output=json", "--if-revision", str(plan["revision"]), "--request-id", "enable", "shell", "on")
	noop := c.json("", 0, "--output=json", "--dry-run", "shell", "on")
	if mapping(noop["data"])["would_change"] != false || enabled["changed"] != true {
		t.Fatal("incorrect preview")
	}
	c.json("", 0, "--output=json", "shell", "off")
	again := c.json("", 0, "--output=json", "--request-id", "enable", "shell", "on")
	if again["replayed"] != true || again["operation_id"] != enabled["operation_id"] {
		t.Fatal("lost replay")
	}
	var state object
	check(read(policy, &state))
	if state["enabled"] != false {
		t.Fatal("re-applied replay")
	}
}

func TestJournalCompatibility(t *testing.T) {
	c := isolatedCLI(t)
	a := newApp(c.home)
	key := strings.Repeat("测", 200)
	input := "{\"name\":\"示例🌐\",\"url\":\"https://example.invalid/sub\"}"
	args := []string{"--input", "-", "--request-id", key, "call", "configs.add"}
	first := c.json(input, 0, args...)
	file := filepath.Join(a.store(), str(first["operation_id"])+".json")
	var entry object
	if e := read(file, &entry); e != nil {
		t.Fatal(e)
	}
	entry["fingerprint"] = digest([]byte(`["configs.add","localhost","domino",{"name":"\u793a\u4f8b\ud83c\udf10","url":"https://example.invalid/sub"}]`))
	if e := saveJSON(file, entry); e != nil {
		t.Fatal(e)
	}
	if doc := c.json(input, 0, args...); doc["replayed"] != true {
		t.Fatal("lost v1 replay")
	}
	if doc := c.json(strings.Replace(input, "示例", "另一个", 1), 6, args...); mapping(doc["error"])["code"] != "REQUEST_CONFLICT" {
		t.Fatal(doc)
	}
	entry["state"] = "applying"
	entry["result"] = nil
	if e := saveJSON(file, entry); e != nil {
		t.Fatal(e)
	}
	unknown := c.json(input, 6, args...)
	if mapping(unknown["error"])["code"] != "OPERATION_UNCERTAIN" || unknown["changed"] != nil || unknown["effect"] != "unknown" || unknown["operation_id"] != first["operation_id"] {
		t.Fatal(unknown)
	}
	if e := os.Remove(file); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(a.prefs, "subscriptions/index.json"), file); e != nil {
		t.Fatal(e)
	}
	b := c.invoke("{\"id\":\""+str(first["operation_id"])+"\"}", 3, "--input", "-", "call", "operations.get")
	if bytes.Contains(b, []byte("example.invalid")) {
		t.Fatal("symlink disclosed registry")
	}
}

func TestRemoteWithoutInstallation(t *testing.T) {
	c := isolatedCLI(t)
	remoteHome := t.TempDir()
	bin := t.TempDir()
	// A local shell emulates the remote login. No SSH server or network.
	stub := "#!/bin/sh\nfor arg do script=$arg; done\ncd \"$HOME\" || exit 1\nprintf 'fixture login banner\\n'\nexec /bin/sh -c \"$script\"\n"
	if e := os.WriteFile(filepath.Join(bin, "ssh"), []byte(stub), 0700); e != nil {
		t.Fatal(e)
	}
	invoke := func(input string, cmdArgs ...string) object {
		t.Helper()
		cmd := exec.Command(c.path, append([]string{"--output=json"}, cmdArgs...)...)
		cmd.Env = []string{"HOME=" + remoteHome, "PATH=" + bin + ":/usr/bin:/bin", "DOMINO_NO_UPDATE_CHECK=1"}
		cmd.Stdin = strings.NewReader(input)
		b, e := cmd.CombinedOutput()
		if e != nil || bytes.Contains(b, []byte("PRIVATE")) || bytes.Contains(b, []byte("banner")) {
			t.Fatalf("invalid remote response (%v): %.120s", e, b)
		}
		var result object
		if json.Unmarshal(b, &result) != nil || result["ok"] != true || result["target"] != "demo@fixture" {
			t.Fatal("invalid envelope")
		}
		files, _ := filepath.Glob(filepath.Join(remoteHome, ".domino-apply-*"))
		if len(files) != 0 {
			t.Fatal("staging directory leaked")
		}
		return result
	}
	invoke("", "demo@fixture", "list")
	invoke("", "list", "demo@fixture")
	payload := "{\"name\":\"fixture\",\"url\":\"https://example.invalid/PRIVATE\"}"
	args := []string{"--input", "-", "--request-id", "add-A", "demo@fixture", "call", "configs.add"}
	first := invoke(payload, args...)
	again := invoke(payload, args...)
	if again["operation_id"] != first["operation_id"] || again["replayed"] != true {
		t.Fatal("remote replay lost")
	}
	if _, e := os.Stat(filepath.Join(remoteHome, ".local/share/domino/cli/domino")); !os.IsNotExist(e) {
		t.Fatal("implicitly installed CLI")
	}
}

func TestRejectAmbiguousRemoteMessage(t *testing.T) {
	result := object{"schema_version": 1, "ok": true, "operation": "capabilities", "target": "localhost", "client": "domino", "operation_id": strings.Repeat("a", 32), "revision": nil, "changed": false, "replayed": false, "effect": "none", "data": object{}, "error": nil}
	raw, _ := json.Marshal(result)
	wire := []byte("banner\nmarker\n" + string(raw) + "\nmarker\n")
	if _, e := decodeRemote(wire, "marker", "capabilities", 0); e != nil {
		t.Fatal(e)
	}
	if _, e := decodeRemote(append(wire, wire...), "marker", "capabilities", 0); e == nil {
		t.Fatal("accepted ambiguous reply")
	}
	if _, e := decodeRemote(wire, "marker", "capabilities", 3); e == nil {
		t.Fatal("ignored failed exit")
	}
}

func TestReadOnlyListRejectsLegacyMutations(t *testing.T) {
	c := isolatedCLI(t)
	c.invoke("", 0, "add", "first", "--url", "https://example.invalid/sub")
	c.invoke("", 1, "list", "--remove", "first")
	if rows := sequence(c.json("", 0, "list", "--json")["configs"]); len(rows) != 1 {
		t.Fatal("list mutated registry")
	}
	for _, args := range [][]string{{"test", "--all"}, {"test", "all"}, {"delay"}} {
		if op, e := translateAgent(args, object{}); e != nil || op != "delay.summary" {
			t.Errorf("bad summary: %v", args)
		}
	}
}

func TestAgentFlagForms(t *testing.T) {
	for _, command := range []string{"export --output=json", "host export --output json", "uninstall --dry-run", "host uninstall --dry-run", "completion --input", "export --output config.json"} {
		if isMachine(strings.Fields(command)) {
			t.Error(command)
		}
	}
	c := isolatedCLI(t)
	c.json("{}", 0, "--input=-", "call", "configs.list")
	for _, command := range []string{"--output=bad list", "--request-id=abc list", "--protocol-version=2 status", "--if-revision=abc list", "--dry-run=no list", "--non-interactive=false list"} {
		c.json("", 2, strings.Fields(command)...)
	}
}
