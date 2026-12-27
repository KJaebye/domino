// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type protocol struct {
	Operations map[string]object
	Result     object
}

func protocolInfo() protocol {
	data, _ := assets.ReadFile("assets/protocol.json")
	var spec protocol
	if err := json.Unmarshal(data, &spec); err != nil {
		panic(err)
	}
	return spec
}
func (a *app) runtimeAvailable() bool {
	for _, path := range []string{filepath.Join(a.data, "config.json"), filepath.Join(filepath.Dir(a.data), "mihomo")} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
func agentPlatform(definition object) bool {
	for _, platform := range sequence(definition["platforms"]) {
		if platform == runtime.GOOS {
			return true
		}
	}
	return false
}
func (a *app) capabilities(spec protocol) object {
	installed := a.runtimeAvailable()
	operations := []object{}
	for _, name := range names(spec.Operations) {
		op := spec.Operations[name]
		supported := agentPlatform(op)
		if op["write"] == true {
			op["dry_run_result"] = object{"type": "object", "properties": object{"operation": object{"type": "string", "minLength": 1}, "dry_run": object{"type": "boolean"}, "would_change": object{"type": "boolean"}}, "required": []string{"operation", "would_change", "dry_run"}, "additionalProperties": true}
		}
		op["operation"], op["available"] = name, supported && (installed || op["requires_installation"] != true)
		op["invocation"] = []string{"domino", "--output", "json", "--input", "-", "call", name}
		operations = append(operations, op)
	}
	return object{"availability_scope": "platform and installation support; controller reachability and authorization are checked when executing", "revision_scope": "managed configuration and manual runtime selections", "protocol_versions": []int{1}, "application_version": version, "result_envelope": spec.Result, "platform": runtime.GOOS, "client": "domino", "installed": installed, "operations": operations, "effects": []string{"none", "applied", "rolled_back", "unknown"}, "controls": object{"input": "stdin or private JSON file", "if_revision": "sha256", "request_id": "1-200 characters", "dry_run": true}}
}
func (a *app) revision() string {
	hash := sha256.New()
	root := filepath.Dir(a.data)
	for _, path := range []string{filepath.Join(root, "shell-policy.json"), filepath.Join(root, "tun-policy.json"), filepath.Join(a.data, "config.json"), filepath.Join(a.data, "subscription.json"), filepath.Join(a.data, "source/metadata.json"), filepath.Join(a.data, "source/config.json"), filepath.Join(a.prefs, "subscriptions/index.json"), filepath.Join(a.prefs, "rules.json"), filepath.Join(a.prefs, "system-proxy.json"), filepath.Join(a.prefs, "linux-system-proxy.json")} {
		rel, _ := filepath.Rel(a.home, path)
		hash.Write([]byte(rel))
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			data = []byte("<absent>")
		}
		if doc, e := document(data); e == nil {
			data, _ = canonical(doc)
		}
		hash.Write(data)
	}
	if c, err := a.connect(); err == nil {
		defer c.client.CloseIdleConnections()
		var cfg record
		if c.request("GET", "/configs", nil, &cfg) == nil {
			picks, _ := c.selections()
			b, _ := canonical(object{"mode": cfg.text("mode"), "log-level": cfg.text("log-level"), "selections": picks})
			hash.Write(b)
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}
func machineArgs(args []string) (options, []string, error) {
	flags := options{}
	var rest []string
	for len(args) > 0 {
		word := args[0]
		args = args[1:]
		key, value, inline := strings.Cut(word, "=")
		switch key {
		case "--output", "--input", "--protocol-version", "--if-revision", "--request-id":
			if !inline {
				if len(args) == 0 {
					return nil, nil, errUsage
				}
				value = args[0]
				args = args[1:]
			}
			if value == "" {
				return nil, nil, errUsage
			}
			flags[key[2:]] = value
		case "--dry-run", "--non-interactive":
			if inline {
				return nil, nil, errUsage
			}
			flags[key[2:]] = "yes"
		default:
			rest = append(rest, word)
		}
	}
	if flags["output"] != "" && flags["output"] != "json" || len(rest) == 0 {
		return nil, nil, errUsage
	}
	return flags, rest, nil
}

var invalidInputFile = errors.New("expected private JSON input")

func agentInput(path string) (object, error) {
	if path == "" {
		return object{}, nil
	}
	f := os.Stdin
	if path != "-" {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, invalidInputFile
		}
		f, err = os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if opened, e := f.Stat(); e != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
			return nil, invalidInputFile
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, 1048577))
	var input object
	if err != nil || len(b) > 1048576 || json.Unmarshal(b, &input) != nil || input == nil {
		return nil, errors.New("invalid JSON input")
	}
	return input, nil
}

func translateAgent(args []string, p object) (string, error) {
	if len(args) == 0 {
		return "", errUsage
	}
	cmd := args[0]
	if cmd == "configs" {
		if len(args) == 1 {
			return "configs.list", nil
		}
		if !strings.HasPrefix(args[1], "-") {
			switch args[1] {
			case "list", "add", "remove", "rename", "switch", "update", "set-url":
				return translateAgent(args[1:], p)
			}
			return "", errUsage
		}
		flags, rest, e := arguments(args[1:], "update-all json batch", "add update use remove rename set-url url new-name")
		if e != nil || len(rest) > 0 {
			return "", errUsage
		}
		op := ""
		for _, key := range strings.Fields("add update use remove rename set-url update-all") {
			if v := flags[key]; v != "" {
				if op != "" {
					return "", errUsage
				}
				if key == "update-all" {
					op = "update_all"
					continue
				}
				p["name"] = v
				op = key
				if op == "use" {
					op = "switch"
				}
			}
		}
		if flags["url"] != "" {
			p["url"] = flags["url"]
		}
		if flags["new-name"] != "" {
			p["new_name"] = flags["new-name"]
		}
		if op == "" {
			op = "list"
		}
		return "configs." + op, nil
	}
	if cmd == "call" && len(args) == 2 {
		return args[1], nil
	}
	opts, values, err := arguments(args[1:], "json all custom batch", "node group name set lines limit match kind update close interval config timeout url backup service stack exclude source")
	if err != nil {
		return "", err
	}
	for k, v := range opts {
		switch k {
		case "json", "batch":
			continue
		case "lines", "limit", "timeout", "interval":
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return "", errUsage
			}
			p[k] = n
		case "custom":
			p[k] = true
		case "set":
			p["value"] = v
		case "source":
			if cmd != "scan" {
				return "", errUsage
			}
			p["path"] = v
		case "close":
			p["id"] = v
		case "update":
			p["name"] = v
		case "all":
			continue
		case "exclude":
			p[k] = strings.Split(v, "\n")
		default:
			p[k] = v
		}
	}
	if opts["all"] != "" && ((cmd != "connections" && cmd != "test" && cmd != "delay") || opts["close"] != "") {
		return "", errUsage
	}
	max := 0
	switch cmd {
	case "add", "switch", "update", "remove", "set-url", "log", "test", "delay", "shell", "proxy", "tun":
		max = 1
	case "rename", "rules":
		max = 2
	}
	if cmd == "rules" && (len(values) == 1 || len(values) == 2 && values[0] != "add" && values[0] != "remove") {
		return "", errUsage
	}
	if len(values) > max {
		return "", errUsage
	}
	first := ""
	if len(values) > 0 {
		first = values[0]
	}
	switch cmd {
	case "capabilities", "--version", "--help":
		return "capabilities", nil
	case "status":
		return "status.get", nil
	case "scan":
		if len(values) != 0 {
			return "", errUsage
		}
		if p["path"] != nil {
			return "source.inspect", nil
		}
		return "source.list", nil
	case "list":
		return "configs.list", nil
	case "add", "switch", "rename", "remove", "set-url", "update":
		if cmd == "update" && first == "all" {
			return "configs.update_all", nil
		}
		if first != "" {
			p["name"] = first
		}
		if len(values) == 2 {
			p["new_name"] = values[1]
		}
		return "configs." + cmd, nil
	case "nodes":
		return "nodes.list", nil
	case "select":
		if opts["node"] == "" || opts["group"] == "" {
			return "", errUsage
		}
		return "nodes.select", nil
	case "mode", "log":
		if first != "" && p["value"] != nil {
			return "", errUsage
		}
		if cmd == "log" {
			cmd = "log-level"
		}
		if first != "" {
			p["value"] = first
		}
		if p["value"] != nil {
			return cmd + ".set", nil
		}
		return cmd + ".get", nil
	case "connections":
		if opts["all"] != "" {
			return "connections.clear", nil
		}
		if p["id"] != nil {
			return "connections.close", nil
		}
		return "connections.list", nil
	case "traffic":
		return "traffic.sample", nil
	case "rules":
		if len(values) == 2 {
			p["rule"] = values[1]
			return "rules." + first, nil
		}
		return "rules.list", nil
	case "providers":
		if p["name"] != nil {
			return "providers.update", nil
		}
		return "providers.list", nil
	case "start", "stop", "restart", "rollback":
		return "service." + cmd, nil
	case "shell", "proxy", "tun":
		if first == "" {
			first = "status"
		}
		return cmd + "." + first, nil
	case "logs":
		return "logs.read", nil
	case "test", "delay":
		if opts["all"] != "" && (first != "" || p["config"] != nil || p["node"] != nil || p["group"] != nil) {
			return "", errUsage
		}
		if first != "" && first != "all" {
			p["name"] = first
		}
		if p["name"] == nil && p["group"] == nil && p["node"] == nil && p["config"] == nil {
			return "delay.summary", nil
		}
		return "delay.test", nil
	}
	return "", errUsage
}

func (a *app) operationArgs(op string, p object) ([]string, error) {
	command, verb, _ := strings.Cut(op, ".")
	args := []string{command}
	switch command {
	case "configs":
		if verb == "update_all" {
			return []string{"update", "all", "--json"}, nil
		}
		args = []string{verb}
		if verb != "list" {
			name := str(p["name"])
			if p["id"] != nil {
				s, err := a.subscriptions()
				if err != nil {
					return nil, err
				}
				for _, item := range s.items {
					if item.text("id") == p["id"] {
						name = item.text("name")
						break
					}
				}
			}
			if name == "" {
				return nil, errUsage
			}
			if verb == "update" && name == "all" {
				return []string{"configs", "--update=all", "--json"}, nil
			}
			args = append(args, name)
			if verb == "rename" {
				args = append(args, str(p["new_name"]))
			}
			if verb == "add" || verb == "set-url" {
				if !validURL(str(p["url"])) {
					return nil, errUsage
				}
				args = append(args, "--url", str(p["url"]))
			}
		}
	case "service":
		args = []string{verb}
		if verb == "rollback" && p["backup"] != nil {
			args = append(args, "--backup", str(p["backup"]))
		}
		args = append(args, "--batch")
		return args, nil
	case "nodes":
		if verb == "select" {
			return []string{"select", "--node", str(p["node"]), "--group", str(p["group"])}, nil
		}
	case "mode", "log-level":
		if verb == "set" {
			args = append(args, "--set", str(p["value"]))
		}
	case "rules":
		if verb != "list" {
			args = append(args, verb, str(p["rule"]))
		} else if p["custom"] == true {
			args = append(args, "--custom")
		}
	case "connections":
		if verb == "clear" {
			args = append(args, "--all")
		} else if verb == "close" {
			args = append(args, "--close", str(p["id"]))
		}
	case "source":
		args = []string{"scan"}
		if p["path"] != nil {
			args = append(args, "--source", str(p["path"]))
		}
	case "shell", "proxy", "tun":
		args = append(args, verb)
		if command != "shell" {
			args = append(args, "--batch")
		}
	case "providers":
		if verb == "update" {
			args = append(args, "--update", str(p["name"]))
		}
	case "delay":
		args = []string{"test"}
		if p["name"] != nil {
			args = append(args, str(p["name"]))
		}
	case "traffic":
	default:
		return nil, errUsage
	}
	for _, key := range []string{"group", "node", "limit", "match", "kind", "interval", "timeout", "url", "config", "stack", "service"} {
		if key == "url" && command == "configs" {
			continue
		}
		if val, ok := p[key]; ok {
			args = append(args, "--"+key, fmt.Sprint(val))
		}
	}
	for _, v := range sequence(p["exclude"]) {
		args = append(args, "--exclude", str(v))
	}
	return append(args, "--json"), nil
}

func (a *app) runOperation(op string, p object) (any, error) {
	switch op {
	case "status.get":
		return a.statusJSON(p["check_exit"] != false)
	case "capabilities":
		return a.capabilities(protocolInfo()), nil
	case "operations.list", "operations.get":
		return a.operationHistory(op, p)
	case "logs.read":
		return a.logData(p)
	}
	if op == "bundle.export" || op == "deployment.apply" || op == "service.install" {
		return a.agentBundle(op, p)
	}
	args, err := a.operationArgs(op, p)
	if err != nil {
		return nil, err
	}
	out, err := os.CreateTemp("", "domino-result-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	stdout := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = stdout }()
	if op == "nodes.select" {
		c, e := a.connect()
		if e != nil {
			return nil, e
		}
		defer c.client.CloseIdleConnections()
		picks, e := c.selections()
		if e != nil {
			return nil, e
		}
		group, node := str(p["group"]), str(p["node"])
		if err = c.nodes(options{"group": group, "node": node}); err != nil {
			return nil, err
		}
		return object{"group": group, "node": node, "changed": picks[group] != node}, nil
	} else {
		err = a.run(args)
	}
	if err != nil {
		return nil, err
	}
	if _, err = out.Seek(0, 0); err != nil {
		return nil, err
	}
	var result any
	decoder := json.NewDecoder(out)
	decoder.UseNumber()
	if err = decoder.Decode(&result); err != nil {

		if strings.HasPrefix(op, "service.") {
			return a.statusJSON(false)
		}
		return nil, err
	}
	if op == "source.inspect" {
		rows := sequence(mapping(result)["sources"])
		if len(rows) == 0 {
			return object{"source": "none", "config": nil, "compatible_config_found": false, "healthy": false, "proxy": nil, "exit_checked": false}, nil
		}
		return rows[0], nil
	}
	if strings.HasPrefix(op, "configs.") && op != "configs.update_all" {
		return a.agentProfiles(result)
	}
	return result, nil
}
func (a *app) store() string { return filepath.Join(a.home, ".local/state/domino/operations") }
func (a *app) safeJournal() error {
	root := a.store()
	return noLinks(filepath.Join(a.home, ".local"), filepath.Dir(filepath.Dir(root)), filepath.Dir(root), root, filepath.Join(root, "requests"))
}
func (a *app) operationHistory(op string, p object) (any, error) {
	if e := a.safeJournal(); e != nil {
		return nil, e
	}
	root := a.store()
	if op == "operations.get" {
		id := str(p["id"])
		if key := str(p["request_id"]); key != "" {
			var ref record
			path := filepath.Join(root, "requests", digest([]byte(key))+".json")
			if err := noLinks(path); err != nil {
				return nil, err
			}
			if err := read(path, &ref); err != nil {
				return nil, err
			}
			id = ref.text("operation_id")
		}
		if !identifier.MatchString(id) {
			return nil, errUsage
		}
		var result object
		path := filepath.Join(root, id+".json")
		if e := noLinks(path); e != nil {
			return nil, e
		}
		err := read(path, &result)
		if err == nil && (result["operation_id"] != id || result["schema_version"] != float64(1)) {
			return nil, errUsage
		}
		return result, err
	}
	items := []object{}
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if !identifier.MatchString(strings.TrimSuffix(entry.Name(), ".json")) || !entry.Type().IsRegular() {
			continue
		}
		var row object
		if err = read(filepath.Join(root, entry.Name()), &row); err != nil {
			return nil, err
		}
		delete(row, "result")
		delete(row, "fingerprint")
		items = append(items, row)
	}
	sort.Slice(items, func(i, j int) bool { return str(items[i]["created_at"]) > str(items[j]["created_at"]) })
	limit := 20
	if n, ok := p["limit"].(float64); ok {
		limit = int(n)
	}
	if limit < 1 || limit > 1000 {
		return nil, errUsage
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return object{"operations": items}, nil
}

func (a *app) agent(args []string) int {
	id, err := token()
	if err != nil {
		return 1
	}
	doc := object{"schema_version": 1, "operation": nil, "target": "localhost", "operation_id": id, "revision": nil, "client": "domino", "ok": false, "changed": false, "effect": "none", "replayed": false, "data": nil, "error": nil}
	fail := func(code string, status int) int {
		messages := map[string]string{
			"NOT_INSTALLED":          a.tr("Domino runtime is not installed on the target.", "目标设备未安装 Domino 运行环境。"),
			"INVALID_ARGUMENT":       a.tr("Arguments do not match the command definition. See capabilities.", "参数与命令定义不匹配，请查看 capabilities。"),
			"MISSING_ARGUMENT":       a.tr("Required argument missing.", "缺少必填参数。"),
			"UNSUPPORTED_OPERATION":  a.tr("This operation is not available through the machine protocol.", "该操作尚未接入机器协议。"),
			"SUBSCRIPTION_NOT_FOUND": a.tr("Profile not found", "未找到配置"),
			"OPERATION_FAILED":       a.tr("Operation failed", "操作失败"),
		}
		message := messages[code]
		if message == "" {
			message = code
		}
		issue := object{"code": code, "message": message, "retryable": status == 5}
		if code == "REVISION_CONFLICT" {
			issue["details"] = object{"current_revision": doc["revision"]}
		}
		if code == "OPERATION_UNCERTAIN" {
			issue["details"] = object{"operation_id": doc["operation_id"]}
		}
		doc["error"] = issue
		output(doc)
		return status
	}
	opts, rest, err := machineArgs(args)
	if err != nil {
		return fail("INVALID_ARGUMENT", 2)
	}
	if opts["request-id"] != "" && opts["dry-run"] != "" {
		return fail("INVALID_ARGUMENT", 2)
	}
	if opts["protocol-version"] != "" && opts["protocol-version"] != "1" {
		return fail("UNSUPPORTED_PROTOCOL", 2)
	}
	if utf8.RuneCountInString(opts["request-id"]) > 200 {
		return fail("INVALID_ARGUMENT", 2)
	}
	for _, arg := range rest {
		if arg == "-h" || arg == "--help" || arg == "--version" {
			rest = []string{"capabilities"}
			break
		}
	}
	p := object{}
	if reservedCommand(rest[0]) {
		return fail("INVALID_ARGUMENT", 2)
	}
	target := ""
	if len(rest) > 1 && !isCommand(rest[0]) && !strings.HasPrefix(rest[0], "-") {
		target = rest[0]
		rest = rest[1:]
		if duplicate, _ := trailingTarget(rest); duplicate != "" {
			return fail("INVALID_ARGUMENT", 2)
		}
	} else {
		target, rest = trailingTarget(rest)
	}
	var remoteHost remote
	if !localTarget(target) {
		remoteHost, rest, err = remoteArgs(target, rest)
		if err != nil || len(rest) == 0 {
			return fail("INVALID_ARGUMENT", 2)
		}
		doc["target"] = remoteHost.target
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "completion", "language", "lang", "ui", "doctor", "catch", "uninstall", "env", "upgrade":
			return fail("UNSUPPORTED_OPERATION", 3)
		case "configs", "list":
			if len(rest) == 3 && rest[1] == "--import-current" || len(rest) == 2 && strings.HasPrefix(rest[1], "--import-current=") {
				doc["operation"] = "configs.snapshot"
				return fail("UNSUPPORTED_OPERATION", 3)
			}
		}
	}
	op, err := translateAgent(rest, p)
	definition := protocolInfo().Operations[op]
	if err != nil {
		return fail("INVALID_ARGUMENT", 2)
	}
	if definition == nil {
		if rest[0] == "call" {
			return fail("UNSUPPORTED_OPERATION", 3)
		}
		return fail("INVALID_ARGUMENT", 2)
	}
	doc["operation"] = op
	input, e := agentInput(a.expand(opts["input"]))
	if errors.Is(e, invalidInputFile) {
		return fail("INVALID_INPUT_FILE", 2)
	}
	if e != nil {
		return fail("INVALID_INPUT", 2)
	}
	for k, v := range input {
		p[k] = v
	}
	for _, field := range sequence(mapping(definition["parameters"])["required"]) {
		if _, ok := p[str(field)]; !ok {
			return fail("MISSING_ARGUMENT", 2)
		}
	}
	if validateInput(definition, p) != nil {
		return fail("INVALID_ARGUMENT", 2)
	}
	if rev := opts["if-revision"]; rev != "" && !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(rev) {
		return fail("INVALID_ARGUMENT", 2)
	}
	if remoteHost.target != "" {
		result, status, e := a.remoteOperation(remoteHost, op, opts, p)
		if errors.Is(e, invalidRemoteResponse) {
			return fail("INVALID_REMOTE_RESPONSE", 5)
		}
		if e != nil {
			return fail("REMOTE_OPERATION_FAILED", 5)
		}
		result["target"] = remoteHost.target
		output(result)
		return status
	}
	if !agentPlatform(definition) {
		return fail("UNSUPPORTED_PLATFORM", 3)
	}
	if definition["requires_installation"] == true && !a.runtimeAvailable() {
		return fail("NOT_INSTALLED", 3)
	}
	write := definition["write"] == true
	if !write && (opts["dry-run"] != "" || opts["if-revision"] != "" || opts["request-id"] != "") {
		return fail("INVALID_ARGUMENT", 2)
	}
	if write && opts["dry-run"] == "" {
		if a.safeJournal() != nil || noLinks(filepath.Join(a.home, ".local/share")) != nil {
			return fail("UNSAFE_STORAGE", 3)
		}
		if err = os.MkdirAll(filepath.Join(a.home, ".local/share"), 0700); err != nil {
			return fail("UNSAFE_STORAGE", 3)
		}
	}
	status := 0
	failureCode := "OPERATION_FAILED"
	run := func() error {
		rev := a.revision()
		doc["revision"] = rev
		params := p
		if op == "deployment.apply" || op == "service.install" {
			params = object{"bundle_sha256": p["bundle_sha256"]}
		}
		fingerprint, _ := canonical(object{"operation": op, "parameters": params})
		fingerprintHash := digest(fingerprint)
		key := opts["request-id"]

		if key == "" {
			key = id
		}
		root := a.store()
		ref := filepath.Join(root, "requests", digest([]byte(key))+".json")
		path := filepath.Join(root, id+".json")
		if write && opts["dry-run"] == "" {
			if noLinks(root, filepath.Dir(root), filepath.Dir(ref), ref) != nil {
				failureCode = "UNSAFE_STORAGE"
				return errors.New("invalid storage")
			}
			var prior record
			if err := read(ref, &prior); err == nil {
				var stored struct {
					Fingerprint string
					State       string
					OperationID string `json:"operation_id"`
					Result      object
					Exit        int `json:"exit_code"`
				}
				previous := prior.text("operation_id")
				file := filepath.Join(root, previous+".json")
				if !identifier.MatchString(previous) || noLinks(file) != nil || read(file, &stored) != nil || stored.OperationID != previous {
					failureCode = "INVALID_OPERATION_RECORD"
					status = 1
					return errUsage
				}
				if stored.Fingerprint != fingerprintHash && stored.Fingerprint != legacyFingerprint(op, "localhost", params) {
					failureCode = "REQUEST_CONFLICT"
					status = 6
					return errUsage
				}
				if stored.State != "complete" || stored.Result == nil {
					doc["operation_id"] = previous
					doc["changed"] = nil
					doc["effect"] = "unknown"
					failureCode = "OPERATION_UNCERTAIN"
					status = 6
					return errUsage
				}
				doc = stored.Result
				doc["replayed"] = true
				status = stored.Exit
				return nil
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if opts["if-revision"] != "" && opts["if-revision"] != rev {
			failureCode = "REVISION_CONFLICT"
			status = 6
			return errUsage
		}
		if strings.HasPrefix(op, "shell.") {
			if _, _, e := a.readShellPolicy(strings.TrimPrefix(op, "shell.")); e != nil {
				status = 3
				failureCode = "SHELL_POLICY_INVALID"
				return e
			}
		}
		if opts["dry-run"] != "" {
			change, e := a.preview(op, p, write)
			if e != nil {
				status = 3
				if errors.Is(e, errPreviewProfileMissing) {
					failureCode = "SUBSCRIPTION_NOT_FOUND"
				}
				if op == "service.rollback" {
					status = 8
				}
				return e
			}
			plan := object{"operation": op, "would_change": change, "dry_run": true}
			if strings.HasPrefix(op, "shell.") {
				plan["current_shell_applied"] = false
				plan["policy_only"] = true
			}
			doc["data"] = plan
			doc["ok"] = true
			return nil
		}
		entry := object{"schema_version": 1, "operation": op, "operation_id": id, "fingerprint": fingerprintHash, "target": "localhost", "state": "applying", "before_revision": rev, "created_at": time.Now().UTC().Format(time.RFC3339Nano)}
		if write {
			if err := saveJSON(path, entry); err != nil {
				return err
			}
			if err := saveJSON(ref, object{"operation_id": id}); err != nil {
				return err
			}
		}
		data, err := a.runOperation(op, p)
		if err != nil {
			status = 3
			code := "OPERATION_FAILED"
			if strings.HasPrefix(op, "operations.") && os.IsNotExist(err) {
				code = "OPERATION_NOT_FOUND"
			}
			doc["error"] = object{"code": code, "message": "Operation failed", "retryable": false}
			if write {
				doc["effect"] = "unknown"
				doc["changed"] = nil
			}
		} else {
			doc["ok"] = true
			doc["data"] = data
			if write {
				doc["revision"] = a.revision()
				doc["changed"] = doc["revision"] != rev
				if row, ok := data.(object); ok && row["changed"] != nil {
					doc["changed"] = row["changed"]
				}
				if doc["changed"] == true {
					doc["effect"] = "applied"
				}
			}
		}
		if write {
			entry["result"], entry["exit_code"], entry["state"], entry["finished_at"] = doc, status, "complete", time.Now().UTC().Format(time.RFC3339Nano)
			return saveJSON(path, entry)
		}
		return nil
	}
	if write && opts["dry-run"] == "" {
		err = a.locked(run)
	} else {
		err = run()
	}
	if err != nil {
		if status == 0 {
			status = 3
		}
		return fail(failureCode, status)
	}
	output(doc)
	return status
}

func isMachine(args []string) bool {
	if len(args) == 0 || args[0] == "completion" {
		return false
	}
	command := func(name string) bool { return args[0] == name || len(args) > 1 && args[1] == name }
	for i, v := range args {
		key, value, inline := strings.Cut(v, "=")
		switch key {
		case "--output":
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			if i == 0 || value == "json" && !command("export") {
				return true
			}
		case "--protocol-version", "--non-interactive", "--input", "--if-revision", "--request-id":
			return true
		case "--dry-run":
			if !command("uninstall") {
				return true
			}
		}
	}
	return false
}
