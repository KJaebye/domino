// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/term"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type remote struct {
	target string
	flags  []string
}

func remoteArgs(target string, args []string) (remote, []string, error) {
	r := remote{}
	var rest []string
	username := ""
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		key, v, inline := strings.Cut(arg, "=")
		switch key {
		case "--identity", "--user", "--ssh-port":
			if !inline {
				if len(args) == 0 {
					return r, nil, errUsage
				}
				v = args[0]
				args = args[1:]
			}
			if v == "" {
				return r, nil, errUsage
			}
			if key == "--identity" {
				r.flags = append(r.flags, "-i", v)
			}
			if key == "--user" {
				username = v
			}
			if key == "--ssh-port" {
				n := options{"port": v}.number("port", 0)
				if n < 1 || n > 65535 {
					return r, nil, errUsage
				}
				r.flags = append(r.flags, "-p", v)
			}
		case "--batch":
			r.flags = append(r.flags, "-o", "BatchMode=yes")
			rest = append(rest, arg)
		default:
			rest = append(rest, arg)
		}
	}
	if user, host, ok := strings.Cut(target, "@"); ok {
		if user == "" || username != "" && user != username {
			return r, nil, errUsage
		}
		username, target = user, host
	}
	if strings.HasPrefix(target, "[") && strings.HasSuffix(target, "]") {
		target = target[1 : len(target)-1]
	}
	if net.ParseIP(target) == nil && (!regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`).MatchString(target) || regexp.MustCompile(`^[0-9.]+$`).MatchString(target)) {
		return r, nil, errUsage
	}
	if username != "" {
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`).MatchString(username) {
			return r, nil, errUsage
		}
		target = username + "@" + target
	}
	r.target = target
	return r, rest, nil
}
func (r remote) ssh(script string, input io.Reader, output io.Writer, tty bool) error {
	args := append([]string{"-o", "ConnectTimeout=10"}, r.flags...)
	if tty {
		args = append(args, "-tt")
	}
	cmd := exec.Command("ssh", append(args, "--", r.target, script)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, output, os.Stderr
	return cmd.Run()
}
func (r remote) inspect() (string, string, error) {
	var result bytes.Buffer
	if err := r.ssh("uname -s && uname -m", nil, &result, false); err != nil {
		return "", "", err
	}
	fields := strings.Fields(strings.ToLower(result.String()))
	if len(fields) < 2 {
		return "", "", errors.New("no target architecture")
	}
	system := fields[len(fields)-2]
	arch := map[string]string{"arm64": "arm64", "aarch64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[fields[len(fields)-1]]
	if system != "linux" && system != "darwin" || arch == "" {
		return "", "", errors.New("unsupported target")
	}
	return system, arch, nil
}

func (a *app) remoteCommand(target string, args []string) error {
	r, args, err := remoteArgs(target, args)
	if err != nil || len(args) == 0 {
		return errUsage
	}
	action := args[0]

	bare := len(args) == 1 || len(args) == 2 && args[1] == "--batch"
	if action == "deploy" && bare {
		// A bare redeploy must not replace a legacy user's active profile with
		// whichever profile happens to be selected on the sending computer.
		var probe bytes.Buffer
		if err := r.ssh(`root="$HOME/.local/share/domino"; if test -f "$root/manifest.json" && test -f "$root/cli/domino_cli.py" && ! test -e "$root/cli/domino"; then echo domino-legacy; else echo domino-deploy; fi`, nil, &probe, false); err != nil {
			return err
		}
		switch lastRemoteLine(probe.String()) {
		case "domino-legacy":
			action = "upgrade"
			args[0] = action
		case "domino-deploy":
		default:
			return errors.New("could not identify remote installation")
		}
	}
	if action == "deploy" || action == "plan" {
		return a.deploy(r, action, args[1:])
	}
	upgrade := action == "upgrade" && bare
	executable, _, cleanup, e := r.commandCLI(action == "scan", action == "catch" || action == "init" || action == "install", upgrade)
	if e != nil {
		return e
	}
	defer cleanup()
	var words []string
	interactive := term.IsTerminal(0) && term.IsTerminal(1)
	for _, arg := range args {
		if arg == "--json" || arg == "--batch" || strings.HasPrefix(arg, "--output") {
			interactive = false
		}
		if arg == "--batch" {
			switch action {
			case "rollback", "start", "restart", "stop", "tun", "uninstall", "init", "install", "logs", "proxy":
			default:
				continue
			}
		}
		words = append(words, quote(arg))
	}
	script := "exec " + executable + " " + strings.Join(words, " ")
	if strings.Contains(script, "://") {
		if isMachine(args) {
			return errors.New("pass credentials via --input -")
		}
		return r.ssh("exec sh -s", strings.NewReader(script+"\n"), os.Stdout, false)
	}
	e = r.ssh(script, os.Stdin, os.Stdout, interactive)
	var exit *exec.ExitError
	if action == "scan" && errors.As(e, &exit) && exit.ExitCode() == 3 {
		return errScanUnchecked
	}
	return e
}

func (a *app) deploy(r remote, action string, args []string) error {
	opts, pos, err := arguments(args, sourceFlags, sourceValues)
	if err != nil || len(pos) > 0 {
		return errUsage
	}
	if opts["restart-vscode"] != "" && (opts["vscode"] == "" || opts["no-shell-env"] != "") {
		return errUsage
	}
	system, arch, err := r.inspect()
	if err != nil {
		return err
	}
	if opts["source"] == "" && opts["subscription"] == "" {
		opts["source"], err = a.deploymentSource(opts["batch"] != "")
		if err != nil {
			return err
		}
	}
	if action == "plan" {
		if opts["source"] != "" {
			raw, err := readProfile(a.expand(opts["source"]))
			if err != nil {
				return err
			}
			profile, err := document(raw)
			if err != nil {
				return err
			}
			if _, err = independent(profile, 17897, "127.0.0.1:19091", "plan"); err != nil {
				return err
			}
		} else if !validURL(opts["subscription"]) {
			return errUsage
		}
		fmt.Println(r.target, system, arch, "·", opts.number("proxy-port", 17897))
		return nil
	}
	work, err := os.MkdirTemp("", "domino-deploy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	root := filepath.Join(work, "bundle")
	if err = a.prepareBundle(root, system, arch, opts); err != nil {
		return err
	}
	bundle := filepath.Join(work, "domino.tar.gz")
	if err = pack(root, bundle); err != nil {
		return err
	}
	file, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer file.Close()
	id, err := token()
	if err != nil {
		return err
	}
	stage := "\"$HOME/.domino-deploy-" + id + "\""
	if err = r.ssh("umask 077; mkdir "+stage+" && cat > "+stage+"/bundle.tar.gz", file, os.Stdout, false); err != nil {
		return err
	}
	defer r.ssh("rm -f "+stage+"/bundle.tar.gz "+stage+"/cli/domino; rmdir "+stage+"/cli "+stage, nil, io.Discard, false)
	script := "cd " + stage + " && tar -xzf bundle.tar.gz cli/domino && ./cli/domino init --bundle bundle.tar.gz"
	if opts["batch"] != "" {
		script += " --batch"
	}
	if err = r.ssh(script, os.Stdin, os.Stdout, opts["batch"] == "" && term.IsTerminal(0)); err != nil {
		return err
	}
	if err = r.ssh(`case "$(uname -s):${XDG_CURRENT_DESKTOP-}" in Darwin:*|*:*GNOME*) exec "$HOME/.local/share/domino/cli/domino" proxy on --batch ;; *) if pgrep -u "$(id -u)" -x gnome-shell >/dev/null; then exec "$HOME/.local/share/domino/cli/domino" proxy on --batch; fi; echo 'Desktop proxy unavailable' ;; esac`, nil, os.Stdout, false); err != nil {
		return errors.New("runtime installed but desktop proxy activation failed")
	}
	if opts["vscode"] != "" {
		path := a.expand(opts["vscode-settings"])
		if path == "" {
			path = filepath.Join(a.home, "Library/Application Support/Code/User/settings.json")
		}
		if err = updateVSCode(path, r.target, opts.number("proxy-port", 17897)); err != nil {
			return err
		}
	}
	if opts["restart-vscode"] != "" {
		return r.ssh(`pkill -u "$(id -u)" -f '[.]vscode-server/' || test $? = 1`, nil, os.Stdout, false)
	}
	return nil
}
func updateVSCode(path, target string, port int) error {
	if err := noLinks(path); err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	if err := read(path, &settings); err != nil && !os.IsNotExist(err) {
		return err
	}
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	for _, key := range []string{"remote.SSH.httpProxy", "remote.SSH.httpsProxy"} {
		values := map[string]string{}
		if b := settings[key]; b != nil {
			if err := json.Unmarshal(b, &values); err != nil || values == nil {
				return errors.New("invalid VS Code proxy settings")
			}
		}
		values[target] = fmt.Sprintf("http://127.0.0.1:%d", port)
		settings[key], _ = json.Marshal(values)
	}
	return saveJSON(path, settings)
}

func (a *app) sshAlias(target string) bool {
	b, err := os.ReadFile(filepath.Join(a.home, ".ssh/config"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "Host") {
			continue
		}
		for _, alias := range fields[1:] {
			if strings.EqualFold(alias, target) {
				return true
			}
		}
	}
	return false
}

func (a *app) deploymentSource(batch bool) (string, error) {
	var sources []string
	current := filepath.Join(a.data, "config.json")
	var cfg struct {
		Proxies   []json.RawMessage
		Providers map[string]json.RawMessage `json:"proxy-providers"`
	}
	if read(current, &cfg) == nil && len(cfg.Proxies)+len(cfg.Providers) > 0 {
		sources = append(sources, current)
	}
	for _, path := range a.sources() {
		b, e := readProfile(path)
		if e != nil {
			continue
		}
		doc, e := document(b)
		if e == nil && len(sequence(doc["proxies"]))+len(mapping(doc["proxy-providers"])) > 0 {
			sources = append(sources, path)
		}
	}
	if len(sources) == 0 {
		return "", errors.New("specify a source or subscription")
	}
	if !batch && term.IsTerminal(0) && term.IsTerminal(1) {
		return a.choose(a.tr("Profile", "配置"), sources, "")
	}
	return sources[0], nil
}

// Login banners may precede the probe result.
func lastRemoteLine(out string) string {
	out = strings.TrimSpace(out)
	return out[strings.LastIndexByte(out, '\n')+1:]
}

// Probe before dispatch so a failed write never triggers a second attempt.
// Fresh targets and older installations run a private copy for this command.
func (r remote) commandCLI(force, install, upgrade bool) (string, string, func(), error) {
	const installed = `"$HOME/.local/share/domino/cli/domino"`
	if !force && !install {
		var out bytes.Buffer
		probe := `cli=` + installed + `; if test -x "$cli"; then
 case "$(od -An -tx1 -N4 "$cli" | tr -d '[:space:]')" in
 7f454c46|cffaedfe|feedfacf|cafebabe) "$cli" --version ;;
 esac
 fi`
		if e := r.ssh(probe, nil, &out, false); e != nil {
			return "", "", nil, e
		}
		live := lastRemoteLine(out.String())
		if live == version || upgrade && newer(live, version) {
			return installed, "", func() {}, nil
		}
	}
	dir, cleanup, e := r.stageCLI(install || upgrade)
	if e != nil {
		return "", "", nil, e
	}
	return quote(filepath.Join(dir, "domino")), dir, cleanup, nil
}

// A scan must also work on a fresh target and must not depend on a
// potentially older installation. Stage a private, matching executable.
func (r remote) stageCLI(install bool) (string, func(), error) {
	system, arch, e := r.inspect()
	if e != nil {
		return "", nil, e
	}
	work, e := os.MkdirTemp("", "domino-remote-")
	if e != nil {
		return "", nil, e
	}
	defer os.RemoveAll(work)
	root := filepath.Join(work, "cli")
	binary := filepath.Join(root, "domino")
	if e = cliBinary(binary, system, arch, install); e != nil {
		return "", nil, e
	}
	transfer := binary
	receive := "cat > domino && chmod 700 domino"
	cleanupTargets := ""
	if _, statErr := os.Stat(filepath.Join(root, "domino-targets")); statErr == nil {
		transfer = filepath.Join(work, "cli.tar.gz")
		if e = pack(root, transfer); e != nil {
			return "", nil, e
		}
		receive = "tar -xzf - && chmod 700 domino"
		cleanupTargets = "rm -f domino-targets/SHA256SUMS"
		for _, key := range cliPlatforms {
			cleanupTargets += " domino-targets/domino-" + key
		}
		cleanupTargets += "; rmdir domino-targets 2>/dev/null || :; "
	}
	f, e := os.Open(transfer)
	if e != nil {
		return "", nil, e
	}
	defer f.Close()
	id, e := token()
	if e != nil {
		return "", nil, e
	}
	stage := ".domino-apply-" + id
	var location bytes.Buffer
	cleanup := func() {
		r.ssh(`cd "$HOME"/`+stage+" && { "+cleanupTargets+"rm -f domino bundle.tar.gz && rmdir ../"+stage+"; }", nil, io.Discard, false)
	}
	e = r.ssh(`umask 077; cd "$HOME" && mkdir `+stage+" && cd "+stage+" && pwd && "+receive, f, &location, false)
	if e != nil {
		cleanup()
		return "", nil, e
	}
	lines := strings.Split(strings.TrimSpace(location.String()), "\n")
	dir := lines[len(lines)-1]
	if !filepath.IsAbs(dir) || filepath.Base(dir) != stage {
		cleanup()
		return "", nil, errUsage
	}
	return dir, cleanup, nil
}

func (a *app) remoteOperation(r remote, op string, flags options, params object) (object, int, error) {
	r.flags = append(r.flags, "-o", "BatchMode=yes")
	exe, dir, cleanup, e := r.commandCLI(op == "source.list" || op == "source.inspect", op == "deployment.apply" || op == "service.install", false)
	if e != nil {
		return nil, 5, e
	}
	defer cleanup()
	if op == "deployment.apply" {
		local := a.expand(str(params["bundle"]))
		info, e := os.Lstat(local)
		if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, 3, errUsage
		}
		hash, e := fileHash(local)
		if e != nil || hash != params["bundle_sha256"] {
			return nil, 3, errUsage
		}
		bundle, e := os.Open(local)
		if e != nil {
			return nil, 3, e
		}
		defer bundle.Close()
		dest := filepath.Join(dir, "bundle.tar.gz")
		if e = r.ssh("umask 077; cat > "+quote(dest), bundle, io.Discard, false); e != nil {
			return nil, 5, e
		}
		params["bundle"] = dest
	}
	payload, e := json.Marshal(params)
	if e != nil {
		return nil, 2, e
	}
	script := exe + " --output json --input -"
	for _, key := range []string{"protocol-version", "request-id", "if-revision"} {
		if flags[key] != "" {
			script += " --" + key + " " + quote(flags[key])
		}
	}
	if flags["dry-run"] != "" {
		script += " --dry-run"
	}
	var out bytes.Buffer
	nonce, e := token()
	if e != nil {
		return nil, 5, e
	}
	marker := "DOMINO_RPC_" + nonce
	framed := "printf '\\n%s\\n' " + marker + "; " + script + " call " + quote(op) + "; rc=$?; printf '\\n%s\\n' " + marker + "; exit $rc"
	e = r.ssh(framed, bytes.NewReader(payload), &out, false)
	status := 0
	if e != nil {
		var exit *exec.ExitError
		if !errors.As(e, &exit) || exit.ExitCode() == 255 {
			return nil, 5, e
		}
		status = exit.ExitCode()
	}
	result, e := decodeRemote(out.Bytes(), marker, op, status)
	if e != nil {
		return nil, 5, e
	}
	return result, status, nil
}

var invalidRemoteResponse = errors.New("invalid remote reply")

func decodeRemote(raw []byte, marker, op string, status int) (object, error) {
	parts := bytes.Split(raw, []byte("\n"+marker+"\n"))
	if len(parts) != 3 {
		return nil, invalidRemoteResponse
	}
	var result object
	if json.Unmarshal(parts[1], &result) != nil || result["operation"] != op || result["client"] != "domino" || result["ok"] != (status == 0) || !identifier.MatchString(str(result["operation_id"])) || (result["error"] == nil) != (status == 0) {
		return nil, invalidRemoteResponse
	}
	if validateInput(object{"parameters": protocolInfo().Result}, result) != nil {
		return nil, invalidRemoteResponse
	}
	return result, nil
}
