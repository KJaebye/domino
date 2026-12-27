// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"strings"
	"testing"
)

func TestTargetPosition(t *testing.T) {
	for input, want := range map[string]string{
		"status demo@host --json": "demo@host", "shell on demo@host --batch": "demo@host", "proxy off host": "host", "shell 127.0.0.1": "127.0.0.1", "shell stop": "", "test demo@host": "", "select demo@host": "", "test foo demo@host": "demo@host", "select demo@host --group g --node n": "demo@host", "select demo@host --group g": "", "rename a b": "", "rename a b host": "host", "add demo@host --url https://example.invalid": "", "call configs.list [::1]": "[::1]", "mode --set rule": "", "rules add MATCH,DIRECT": "", "log warning": "", "nodes --group foo": "", "test --config foo": "", "test all --json": "", "test --node demo@host": "",
	} {
		host, rest := trailingTarget(strings.Fields(input))
		expected := input
		if want != "" {
			expected = strings.Replace(input, " "+want, "", 1)
		}
		if host != want || strings.Join(rest, " ") != expected {
			t.Errorf("%s -> %s %v", input, host, rest)
		}
	}
	if localTarget("alice@localhost") {
		t.Fatal("explicit SSH user lost")
	}
	c := isolatedCLI(t)
	c.invoke("", 1, "localhost", "list", "localhost")
	c.json("", 2, "--output=json", "localhost", "list", "localhost")
	c.json("", 0, "--output=json", "configs", "list", "localhost.")
	for _, name := range []string{"localhost", "LOCALHOST", "localhost.", "[::1]", "::1", "127.0.0.1"} {
		c.json("", 0, "list", name, "--json")
		c.json("", 0, name, "list", "--json")
		c.json("", 0, "shell", "status", name, "--json", "--batch")
		if d := c.json("", 0, "--output=json", "call", "configs.list", name); d["target"] != "localhost" {
			t.Fatal(name)
		}
	}
}
