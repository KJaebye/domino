// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"

	icons "github.com/KJaebye/domino/src/domino_assets"
)

const appID = "io.github.kjaebye.domino"
const registerTool = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

func plist(path string, value object) error {
	if err := saveJSON(path, value); err != nil {
		return err
	}
	return exec.Command("/usr/bin/plutil", "-convert", "xml1", path).Run()
}
func makeApp(root string) error {
	return buildMacApp(root, appID)
}
func buildMacApp(root, identity string) error {
	app := filepath.Join(root, "Domino.app")
	binary := filepath.Join(app, "Contents/MacOS/Domino")
	if err := writeLauncher(binary, runtime.GOARCH, identity); err != nil {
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
	displayName := "Domino"
	if identity != appID {
		displayName = "Domino LAN Test"
	}
	info := object{"CFBundleExecutable": "Domino", "CFBundleIdentifier": identity, "CFBundleName": "Domino", "CFBundleDisplayName": displayName, "CFBundlePackageType": "APPL", "CFBundleVersion": "2", "CFBundleIconFile": "Domino.icns", "LSUIElement": true, "DominoManaged": 1, "NSLocalNetworkUsageDescription": "Domino connects directly to local devices and services when a DIRECT rule matches."}
	if err := plist(filepath.Join(app, "Contents/Info.plist"), info); err != nil {
		return err
	}
	if err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", identity, app).Run(); err != nil {
		return err
	}
	if err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app).Run(); err != nil {
		return err
	}
	return verifyLauncherUUID(binary)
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
