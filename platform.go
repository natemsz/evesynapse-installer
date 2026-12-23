// Platform detection: what this machine is, and which install
// steps only make sense on Linux. The installer runs on Linux,
// macOS and Windows; the Linux-only steps (systemd service and
// PostgreSQL provisioning) explain plainly on other systems
// that they need a Linux target, instead of failing obscurely.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// goos is the system the installer works on. A test sets it to run
// another system's steps on a stand-in folder.
var goos = runtime.GOOS

// isLinux reports whether the installer is running on Linux.
func isLinux() bool { return goos == "linux" }

// targetArch is the CPU kind the release ships for this machine:
// amd64 or arm64, the two the release publishes.
func targetArch() string {
	switch runtime.GOARCH {
	case "arm64":
		return "arm64"
	default:
		return "amd64"
	}
}

// platformName reads out the platform for the review screen:
// "linux/amd64", "darwin/arm64", and so on.
func platformName() string { return runtime.GOOS + "/" + runtime.GOARCH }

// releasePlatform is the platform key the releases carry for
// this machine: Linux keeps its bare arch names (arm64, amd64),
// the names the releases have always carried, so installs
// already out there keep updating against the manifests they
// already read. Windows and macOS carry the operating system
// in the key (windows-amd64, darwin-arm64), because the same
// CPU kind ships a different program there. This is the same
// scheme `evesynapse -update` uses.
func releasePlatform() string {
	if runtime.GOOS == "linux" {
		return runtime.GOARCH
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}

// platformOS is the operating system a platform key names:
// linux for the bare arch keys, the part before the dash
// otherwise.
func platformOS(platform string) string {
	if os, _, ok := strings.Cut(platform, "-"); ok {
		return os
	}
	return "linux"
}

// platformArch is the CPU kind a platform key names: the key
// itself on Linux, the part after the operating system
// otherwise.
func platformArch(platform string) string {
	if _, arch, ok := strings.Cut(platform, "-"); ok {
		return arch
	}
	return platform
}

// platformBinaryName is the release file name of the app binary
// for a platform key: evesynapse-<key>, with .exe on Windows.
func platformBinaryName(platform string) string {
	if platformOS(platform) == "windows" {
		return "evesynapse-" + platform + ".exe"
	}
	return "evesynapse-" + platform
}

// platformManifestName is the release file name of the signed
// manifest for a platform key: latest-<key>.json.
func platformManifestName(platform string) string {
	return "latest-" + platform + ".json"
}

// packageManager is the Linux package manager this machine
// has: apt, dnf, pacman or zypper, or "" when none of them is
// on PATH. The installer provisions PostgreSQL and make through
// it, so a Linux machine without one cannot be provisioned.
func packageManager() string {
	for _, pm := range []string{"apt-get", "dnf", "pacman", "zypper"} {
		if commandAvailable(pm) {
			return strings.TrimSuffix(pm, "-get")
		}
	}
	return ""
}

// checkProvisioning is the up-front check, run before the
// prompts: can this machine be provisioned at all? A machine
// that cannot be is told so plainly and the installer stops,
// rather than failing halfway through the install. On Linux
// that means a supported package manager, when the install
// will provision PostgreSQL or build from source (both need
// it). On macOS and Windows it means the network the Go and
// PostgreSQL downloads ride on, when a fetch will be needed.
func checkProvisioning(ctx context.Context, a *answers) error {
	if isLinux() {
		if (a.dbLocal || a.source == sourceBuild) && packageManager() == "" {
			return fmt.Errorf("this Linux machine has no package manager the installer knows (apt, dnf, pacman or zypper), so it cannot install PostgreSQL or the build tools; install PostgreSQL %s or newer and Go %s or newer by hand, then run the installer again", postgresMajorVersion, goVersion)
		}
		return nil
	}
	if needsFetchNetwork(a) {
		if err := checkFetchNetwork(ctx); err != nil {
			return fmt.Errorf("this machine needs the network to fetch Go and PostgreSQL for the install, and it could not be reached: %v", err)
		}
	}
	return nil
}

// commandAvailable reports whether name is on PATH.
func commandAvailable(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// runCmd runs name with args, returning its combined output and
// error. It is the shared helper for the install steps that shell
// out (systemctl, package installs).
//
// It is a variable so that tests can keep it from touching the
// machine they run on.
var runCmd = func(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// hasSystemd reports whether this machine runs systemd.
func hasSystemd() bool {
	if !isLinux() {
		return false
	}
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// serviceActive reports whether a systemd service is active.
// On a machine without systemd it is always false.
func serviceActive(unit string) bool {
	if !hasSystemd() {
		return false
	}
	_, err := runCmd("systemctl", "is-active", "--quiet", unit)
	return err == nil
}
