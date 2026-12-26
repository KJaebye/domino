// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"fmt"
	icons "github.com/KJaebye/domino/src/domino_assets"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

const appID = "io.github.kjaebye.domino"
const registerTool = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

func supervisor(args []string) int {
	if len(args) < 1 || !filepath.IsAbs(args[0]) {
		return 64
	}
	child := exec.Command(args[0], args[1:]...)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 71
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	for {
		select {
		case sig := <-signals:
			child.Process.Signal(sig)
		case err := <-done:
			if err == nil {
				return 0
			}
			if exit, ok := err.(*exec.ExitError); ok {
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					return 128 + int(status.Signal())
				}
				return exit.ExitCode()
			}
			return 71
		}
	}
}
func plist(path string, value object) error {
	if err := saveJSON(path, value); err != nil {
		return err
	}
	return exec.Command("/usr/bin/plutil", "-convert", "xml1", path).Run()
}
func makeApp(root string) error {
	app := filepath.Join(root, "Domino.app")
	binary := filepath.Join(app, "Contents/MacOS/Domino")
	if err := copyFile(filepath.Join(root, "cli/domino"), binary, 0700); err != nil {
		return err
	}
	if err := checkArch(binary, "darwin", runtime.GOARCH); err != nil {
		return err
	}
	if arm, ok := query("/usr/sbin/sysctl", "-in", "hw.optional.arm64"); ok && len(arm) > 0 && arm[0] == '1' && runtime.GOARCH != "arm64" {
		return errors.New("use the arm64 Domino binary on Apple silicon")
	}
	if err := save(filepath.Join(app, "Contents/Resources/Domino.icns"), icons.Icon); err != nil {
		return err
	}
	info := object{"CFBundleExecutable": "Domino", "CFBundleIdentifier": appID, "CFBundleName": "Domino", "CFBundleDisplayName": "Domino", "CFBundlePackageType": "APPL", "CFBundleVersion": "2", "CFBundleIconFile": "Domino.icns", "LSUIElement": true, "DominoManaged": 1, "NSLocalNetworkUsageDescription": "Domino connects directly to local devices and services when a DIRECT rule matches."}
	if err := plist(filepath.Join(app, "Contents/Info.plist"), info); err != nil {
		return err
	}
	if err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", appID, app).Run(); err != nil {
		return err
	}
	return exec.Command("/usr/bin/codesign", "--verify", "--strict", app).Run()
}
func launchSpec(s service, root, config, logs string) object {
	data := filepath.Join(root, "data")
	value := object{"Label": s.label, "ProgramArguments": []string{filepath.Join(root, "Domino.app/Contents/MacOS/Domino"), filepath.Join(root, "mihomo"), "-d", data, "-f", config}, "DominoManaged": 1, "RunAtLoad": true, "KeepAlive": true, "ThrottleInterval": 3, "WorkingDirectory": data, "Umask": 63, "AssociatedBundleIdentifiers": []string{appID}, "StandardOutPath": logs, "StandardErrorPath": logs}
	if s.privileged {
		value["UserName"] = "root"
		value["EnvironmentVariables"] = object{"SAFE_PATHS": filepath.Dir(config)}
	}
	return value
}
