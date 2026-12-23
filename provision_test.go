// Tests for the provisioning and platform code: the version
// constants, the platform keys and download addresses, the
// program-format checks, and the macOS/Windows start-up files.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestGoVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"go1.27.4", "1.27.4", true},
		{"1.27.4", "1.27.4", true},
		{"1.27.5", "1.27.4", true},
		{"1.28.0", "1.27.4", true},
		{"1.27.3", "1.27.4", false},
		{"1.21.0", "1.27.4", false},
		{"go1.27.4", "1.27.5", false},
	}
	for _, c := range cases {
		if got := goVersionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("goVersionAtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

func TestGoDownloadURL(t *testing.T) {
	cases := map[[2]string]string{
		{"linux", "amd64"}:   "https://go.dev/dl/go1.27.4.linux-amd64.tar.gz",
		{"linux", "arm64"}:   "https://go.dev/dl/go1.27.4.linux-arm64.tar.gz",
		{"darwin", "arm64"}:  "https://go.dev/dl/go1.27.4.darwin-arm64.tar.gz",
		{"darwin", "amd64"}:  "https://go.dev/dl/go1.27.4.darwin-amd64.tar.gz",
		{"windows", "amd64"}: "https://go.dev/dl/go1.27.4.windows-amd64.zip",
		{"windows", "arm64"}: "https://go.dev/dl/go1.27.4.windows-arm64.zip",
	}
	for p, want := range cases {
		if got := goDownloadURL(p[0], p[1]); got != want {
			t.Errorf("goDownloadURL(%q, %q) = %q, want %q", p[0], p[1], got, want)
		}
	}
}

func TestPostgresEDBURL(t *testing.T) {
	cases := map[[2]string]string{
		{"darwin", "amd64"}:  "https://get.enterprisedb.com/postgresql/postgresql-18.7-1-osx-binaries.zip",
		{"darwin", "arm64"}:  "https://get.enterprisedb.com/postgresql/postgresql-18.7-1-osx-binaries.zip",
		{"windows", "amd64"}: "https://get.enterprisedb.com/postgresql/postgresql-18.7-1-windows-x64-binaries.zip",
		{"windows", "arm64"}: "https://get.enterprisedb.com/postgresql/postgresql-18.7-1-windows-x64-binaries.zip",
	}
	for p, want := range cases {
		got, err := postgresEDBURL(p[0], p[1])
		if err != nil {
			t.Errorf("postgresEDBURL(%q, %q) error: %v", p[0], p[1], err)
			continue
		}
		if got != want {
			t.Errorf("postgresEDBURL(%q, %q) = %q, want %q", p[0], p[1], got, want)
		}
	}
	if _, err := postgresEDBURL("linux", "amd64"); err == nil {
		t.Errorf("postgresEDBURL(linux) should fail: Linux installs PostgreSQL from its package manager")
	}
}

func TestPlatformNames(t *testing.T) {
	cases := []struct {
		platform, binary, manifest string
	}{
		{"arm64", "evesynapse-arm64", "latest-arm64.json"},
		{"amd64", "evesynapse-amd64", "latest-amd64.json"},
		{"windows-amd64", "evesynapse-windows-amd64.exe", "latest-windows-amd64.json"},
		{"windows-arm64", "evesynapse-windows-arm64.exe", "latest-windows-arm64.json"},
		{"darwin-amd64", "evesynapse-darwin-amd64", "latest-darwin-amd64.json"},
		{"darwin-arm64", "evesynapse-darwin-arm64", "latest-darwin-arm64.json"},
	}
	for _, c := range cases {
		if got := platformBinaryName(c.platform); got != c.binary {
			t.Errorf("platformBinaryName(%q) = %q, want %q", c.platform, got, c.binary)
		}
		if got := platformManifestName(c.platform); got != c.manifest {
			t.Errorf("platformManifestName(%q) = %q, want %q", c.platform, got, c.manifest)
		}
		if got := platformOS(c.platform); got != strings.Split(c.platform, "-")[0] && c.platform != "arm64" && c.platform != "amd64" {
			t.Errorf("platformOS(%q) = %q", c.platform, got)
		}
	}
	if got := platformOS("amd64"); got != "linux" {
		t.Errorf("platformOS(amd64) = %q, want linux", got)
	}
	if got := platformArch("darwin-arm64"); got != "arm64" {
		t.Errorf("platformArch(darwin-arm64) = %q, want arm64", got)
	}
	if got := platformArch("amd64"); got != "amd64" {
		t.Errorf("platformArch(amd64) = %q, want amd64", got)
	}
	// The platform key for this machine is one of the six.
	switch releasePlatform() {
	case "arm64", "amd64", "windows-amd64", "windows-arm64", "darwin-amd64", "darwin-arm64":
	default:
		t.Errorf("releasePlatform() = %q, not a published platform", releasePlatform())
	}
}

func TestPackageManager(t *testing.T) {
	if !isLinux() {
		t.Skip("only the Linux install uses a package manager")
	}
	// The test pins that the detection names a real manager, not
	// that it names a particular one on every machine.
	pm := packageManager()
	switch pm {
	case "apt", "dnf", "pacman", "zypper":
	default:
		t.Errorf("packageManager() = %q, want one of apt, dnf, pacman, zypper", pm)
	}
}

// elfFixture is a minimal ELF header for machine.
func elfFixture(machine uint16) []byte {
	hdr := make([]byte, 20)
	hdr[0], hdr[1], hdr[2], hdr[3] = 0x7f, 'E', 'L', 'F'
	binary.LittleEndian.PutUint16(hdr[18:20], machine)
	return hdr
}

// peFixture is a minimal PE header for machine.
func peFixture(machine uint16) []byte {
	hdr := make([]byte, 64+6)
	hdr[0], hdr[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(hdr[60:64], 64)
	hdr[64], hdr[65], hdr[66], hdr[67] = 'P', 'E', 0, 0
	binary.LittleEndian.PutUint16(hdr[68:70], machine)
	return hdr
}

// machoFixture is a minimal Mach-O header for cputype.
func machoFixture(cputype uint32) []byte {
	hdr := make([]byte, 8)
	binary.LittleEndian.PutUint32(hdr[0:4], 0xfeedfacf)
	binary.LittleEndian.PutUint32(hdr[4:8], cputype)
	return hdr
}

func writeFixture(t *testing.T, data []byte) string {
	t.Helper()
	f, err := os.CreateTemp("", "installer-exe-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestCheckExecutable(t *testing.T) {
	cases := []struct {
		platform string
		data     []byte
		ok       bool
	}{
		{"amd64", elfFixture(elfMachineAMD64), true},
		{"arm64", elfFixture(elfMachineAArch64), true},
		{"amd64", elfFixture(elfMachineAArch64), false},
		{"windows-amd64", peFixture(peMachineAMD64), true},
		{"windows-arm64", peFixture(peMachineARM64), true},
		{"windows-amd64", peFixture(peMachineARM64), false},
		{"darwin-amd64", machoFixture(machOCPUAMD64), true},
		{"darwin-arm64", machoFixture(machOCPUARM64), true},
		{"darwin-amd64", machoFixture(machOCPUARM64), false},
		// A wrong format for the platform is refused.
		{"amd64", peFixture(peMachineAMD64), false},
		{"windows-amd64", elfFixture(elfMachineAMD64), false},
		{"darwin-amd64", elfFixture(elfMachineAMD64), false},
		// Too small to be a program.
		{"amd64", []byte("tiny"), false},
	}
	for _, c := range cases {
		p := writeFixture(t, c.data)
		defer os.Remove(p)
		err := checkExecutable(p, c.platform)
		if c.ok && err != nil {
			t.Errorf("checkExecutable(%q) error: %v", c.platform, err)
		}
		if !c.ok && err == nil {
			t.Errorf("checkExecutable(%q) accepted a bad download", c.platform)
		}
	}
}

func TestFindPostgresBin(t *testing.T) {
	dir := t.TempDir()
	// A tree unpacked into a single folder, the way the
	// EnterpriseDB zip unpacks (pgsql/bin).
	bin := filepath.Join(dir, "pgsql", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"initdb", "pg_ctl", "psql"} {
		if err := os.WriteFile(pgBin(bin, tool), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findPostgresBin(dir)
	if err != nil {
		t.Fatalf("findPostgresBin: %v", err)
	}
	if got != bin {
		t.Errorf("findPostgresBin = %q, want %q", got, bin)
	}
	// A tree with bin at the top level.
	dir2 := t.TempDir()
	bin2 := filepath.Join(dir2, "bin")
	if err := os.MkdirAll(bin2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pgBin(bin2, "initdb"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = findPostgresBin(dir2)
	if err != nil {
		t.Fatalf("findPostgresBin: %v", err)
	}
	if got != bin2 {
		t.Errorf("findPostgresBin = %q, want %q", got, bin2)
	}
	// No tools at all.
	if _, err := findPostgresBin(t.TempDir()); err == nil {
		t.Errorf("findPostgresBin accepted a tree with no tools")
	}
}

func TestLaunchdPlist(t *testing.T) {
	plist := launchdPlist("/Users/nate/evesynapse/evesynapse", "/Users/nate/evesynapse")
	for _, want := range []string{
		"<string>app.evesynapse</string>",
		"<string>/Users/nate/evesynapse/evesynapse</string>",
		"<string>/Users/nate/evesynapse</string>",
		"<key>RunAtLoad</key><true/>",
		"<key>KeepAlive</key><true/>",
		"evesynapse.log",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("launchd plist does not contain %q", want)
		}
	}
}

func TestUnzipRefusesEscape(t *testing.T) {
	// A zip with a path that escapes the directory is refused.
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	entry, err := w.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := unzip(zipPath, dir); err == nil {
		t.Errorf("unzip accepted a path that escapes the directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Errorf("unzip wrote the escaping file")
	}
}

// The fetch hosts do not answer a HEAD the way the check once
// assumed: go.dev refuses it with 405 and the EnterpriseDB
// directory answers 403. A GET that gets any answer below 500
// proves the host is reachable.
func TestProbeFetchHosts(t *testing.T) {
	headRefused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer headRefused.Close()
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer forbidden.Close()
	if err := probeFetchHosts(context.Background(), http.DefaultClient, headRefused.URL, forbidden.URL); err != nil {
		t.Errorf("probeFetchHosts on reachable hosts: %v", err)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer broken.Close()
	if err := probeFetchHosts(context.Background(), http.DefaultClient, broken.URL); err == nil {
		t.Errorf("probeFetchHosts accepted a 502 answer")
	}

	unreachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	unreachableURL := unreachable.URL
	unreachable.Close()
	if err := probeFetchHosts(context.Background(), http.DefaultClient, unreachableURL); err == nil {
		t.Errorf("probeFetchHosts accepted an unreachable host")
	}
}

// TestStartServerLeavesTheServerRunning: the server keeps pg_ctl's
// output open for as long as it runs, and the install must not wait
// for that. The stand-in pg_ctl leaves a process behind the same way.
func TestStartServerLeavesTheServerRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in pg_ctl is a shell script")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 20 &\necho started\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_ctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := startServer(dir, dir, dir); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("startServer waited %s for the server it started", took)
	}
}

// TestStartServerSaysWhy: a failed start carries what pg_ctl and
// the server's log said.
func TestStartServerSaysWhy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in pg_ctl is a shell script")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho could not start server\necho port in use >> \"$4\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_ctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := startServer(dir, dir, dir)
	if err == nil || !strings.Contains(err.Error(), "could not start server") || !strings.Contains(err.Error(), "port in use") {
		t.Errorf("the error does not say why: %v", err)
	}
}

// TestStartScript: the script starts the installer's PostgreSQL
// before the app when it is stopped, and leaves PostgreSQL alone
// when the app's database is somewhere else.
func TestStartScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in programs are shell scripts")
	}
	for _, tc := range []struct{ databaseURL, want string }{
		{"postgres://evesynapse:x@localhost:5432/evesynapse", "status\nstart\napp\n"},
		{"postgres://evesynapse:x@db.example.com:5432/evesynapse", "app\n"},
	} {
		dir := filepath.Join(t.TempDir(), "Eve's $HOME & more")
		bin := filepath.Join(dir, "postgres", "pgsql", "bin")
		for path, body := range map[string]string{
			filepath.Join(bin, "initdb"):                         "",
			filepath.Join(dir, "postgres", "data", "PG_VERSION"): "18\n",
			filepath.Join(dir, ".env"):                           "DATABASE_URL=" + tc.databaseURL + "\n",
			filepath.Join(bin, "pg_ctl"):                         "#!/bin/sh\nfor a; do last=$a; done\necho \"$last\" >> ran\n[ \"$last\" = start ]\n",
			filepath.Join(dir, "evesynapse"):                     "#!/bin/sh\necho app >> ran\n",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		script, err := writeStartScript(&answers{installDir: dir}, filepath.Join(dir, "evesynapse"))
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(script).CombinedOutput(); err != nil {
			t.Fatalf("the script failed: %v (%s)", err, out)
		}
		ran, err := os.ReadFile(filepath.Join(dir, "ran"))
		if err != nil {
			t.Fatal(err)
		}
		if string(ran) != tc.want {
			t.Errorf("with %s the script ran %q, want %q", tc.databaseURL, ran, tc.want)
		}
	}
}

// TestStartMenuEntry: the shortcut's file is made where Windows looks
// for it, also under a name outside the system's own alphabet, and
// taken away again.
func TestStartMenuEntry(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("shortcuts are only for Windows")
	}
	dir := filepath.Join(t.TempDir(), "Капсулёр 舰长 & 100% co")
	t.Setenv("APPDATA", dir)
	script := filepath.Join(dir, startScriptName())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := addLauncher(&answers{}, script); err != nil {
		t.Fatal(err)
	}
	entry, err := launcherPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	var wide []byte
	for _, u := range utf16.Encode([]rune("Капсулёр 舰长")) {
		wide = append(wide, byte(u), byte(u>>8))
	}
	if !bytes.Contains(data, wide) {
		t.Error("the shortcut lost the folder's name")
	}
	if err := removeLauncher(); err != nil {
		t.Fatal(err)
	}
	if isFile(entry) {
		t.Error("the shortcut is still there")
	}
}

// TestMacLauncher: the app opens the site at once when it answers, and
// runs the start script first when it does not. Another app of the same
// name is left alone.
func TestMacLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	onStandInMac(t)
	dir := filepath.Join(t.TempDir(), "Eve's $HOME & more")
	tools := t.TempDir()
	for path, body := range map[string]string{
		filepath.Join(tools, "open"): "#!/bin/sh\necho \"open $1\" >> \"$RAN\"\n",
		filepath.Join(tools, "curl"): "#!/bin/sh\ncase \"$*\" in *--retry*) exit 0 ;; esac\nexit $DOWN\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, startScriptName())
	if err := addLauncher(&answers{}, script); err != nil {
		t.Fatal(err)
	}
	app, err := launcherPath()
	if err != nil {
		t.Fatal(err)
	}
	for down, want := range map[string]string{
		"0": "open http://127.0.0.1:8080/\n",
		"7": "open " + script + "\nopen http://127.0.0.1:8080/\n",
	} {
		ran := filepath.Join(t.TempDir(), "ran")
		cmd := exec.Command(filepath.Join(app, "Contents", "MacOS", "EveSynapse"))
		cmd.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "RAN="+ran, "DOWN="+down)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the launcher failed: %v (%s)", err, out)
		}
		if got, _ := os.ReadFile(ran); string(got) != want {
			t.Errorf("with curl ending in %s it ran %q, want %q", down, got, want)
		}
	}
	if err := removeLauncher(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(app); err == nil {
		t.Error("the app is still there")
	}
	theirs := filepath.Join(app, "Contents", "Info.plist")
	if err := os.MkdirAll(filepath.Dir(theirs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(theirs, []byte("<string>com.example.other</string>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := addLauncher(&answers{}, script); err == nil {
		t.Error("it replaced another program's app")
	}
	if err := removeLauncher(); err != nil || !isFile(theirs) {
		t.Errorf("another program's app is gone (error %v)", err)
	}
}
