// Provisioning on macOS and Windows: Go and PostgreSQL,
// fetched by the installer itself.
//
// On Linux, setup.sh provisions through the package manager.
// macOS and Windows have no package manager the installer can
// rely on, so here the installer fetches the official releases
// directly: the Go tarball or zip from go.dev, and the
// EnterpriseDB PostgreSQL binaries zip. Nothing here assumes
// Homebrew, Chocolatey, or any other third-party tool.
//
// The versions come from versions.go, the one place they live.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// goCacheDir is where a fetched Go lives: under the user's
// cache directory, one folder per version, so a later install
// reuses it instead of downloading again.
func goCacheDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "evesynapse-installer", "go-"+goVersion), nil
}

// goVersionAtLeast reports whether have (a dotted version like
// "1.27.4", with or without a leading "go") is at least want.
func goVersionAtLeast(have, want string) bool {
	have = strings.TrimPrefix(strings.TrimSpace(have), "go")
	want = strings.TrimPrefix(strings.TrimSpace(want), "go")
	hp := strings.Split(have, ".")
	wp := strings.Split(want, ".")
	for i := 0; i < len(hp) || i < len(wp); i++ {
		var h, w int
		if i < len(hp) {
			h, _ = strconv.Atoi(hp[i])
		}
		if i < len(wp) {
			w, _ = strconv.Atoi(wp[i])
		}
		if h < w {
			return false
		}
		if h > w {
			return true
		}
	}
	return true
}

// goVersionOf runs path env GOVERSION and returns the version
// it reports ("go1.27.4"), or "" when it cannot be run.
func goVersionOf(path string) string {
	out, err := exec.Command(path, "env", "GOVERSION").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// systemGo returns the path of a Go on PATH that is new enough
// for the tree, or "" when there is none.
func systemGo() string {
	path, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	if v := goVersionOf(path); v != "" && goVersionAtLeast(v, goVersion) {
		return path
	}
	return ""
}

// goReleaseSHA256 returns the published checksum of the Go
// release file named by filename, from the official download
// listing. A release the listing does not name is refused.
func goReleaseSHA256(ctx context.Context, filename string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://go.dev/dl/?mode=json", nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach the Go download listing: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the Go download listing answered %s", resp.Status)
	}
	var listing []struct {
		Files []struct {
			Filename string `json:"filename"`
			SHA256   string `json:"sha256"`
		} `json:"files"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return "", errors.New("the Go download listing couldn't be read")
	}
	for _, rel := range listing {
		for _, f := range rel.Files {
			if f.Filename == filename {
				return strings.ToLower(strings.TrimSpace(f.SHA256)), nil
			}
		}
	}
	return "", fmt.Errorf("Go %s is not in the official download listing", filename)
}

// downloadFile fetches url to dest, checking it against wantSHA
// (a lowercase hex SHA-256) when one is given. progress is
// called as the bytes move, when it is not nil.
func downloadFile(ctx context.Context, url, dest, wantSHA string, progress func(downloadProgress)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "EveSynapse-Installer")
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	hash := sha256.New()
	var written int64
	buf := make([]byte, 128*1024)
	total := resp.ContentLength
	for {
		n, rerr := io.ReadFull(resp.Body, buf)
		if n > 0 {
			chunk := buf[:n]
			if _, werr := out.Write(chunk); werr != nil {
				return werr
			}
			hash.Write(chunk)
			written += int64(n)
			if progress != nil {
				progress(downloadProgress{Done: written, Total: total})
			}
		}
		if rerr != nil {
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				break
			}
			return rerr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if wantSHA != "" {
		if got := hex.EncodeToString(hash.Sum(nil)); got != wantSHA {
			return errors.New("the download does not match its published checksum; it may have been damaged on the way")
		}
	}
	return nil
}

// ensureGo returns a Go binary new enough to build the tree:
// the system Go when it qualifies, otherwise the official Go
// release for this machine, downloaded and unpacked into the
// cache. The fetched Go is checked against the checksum the
// official download listing publishes for it.
func ensureGo(ctx context.Context, line func(string)) (string, error) {
	if path := systemGo(); path != "" {
		line("Go " + goVersionOf(path) + " is already installed; using it.")
		return path, nil
	}
	dir, err := goCacheDir()
	if err != nil {
		return "", fmt.Errorf("could not find a place to put Go: %v", err)
	}
	bin := filepath.Join(dir, "go", "bin", "go")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if v := goVersionOf(bin); v != "" && goVersionAtLeast(v, goVersion) {
		line("Go " + v + " is already downloaded; using it.")
		return bin, nil
	}
	url := goDownloadURLForThisMachine()
	filename := url[strings.LastIndex(url, "/")+1:]
	line("Downloading Go " + goVersion + " for " + platformName() + "...")
	sha, err := goReleaseSHA256(ctx, filename)
	if err != nil {
		return "", fmt.Errorf("could not check the Go download: %v", err)
	}
	tmp, err := os.CreateTemp("", "evesynapse-go-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if err := downloadFile(ctx, url, tmpPath, sha, nil); err != nil {
		return "", fmt.Errorf("could not download Go %s: %v", goVersion, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if strings.HasSuffix(filename, ".zip") {
		if err := unzip(tmpPath, dir); err != nil {
			return "", fmt.Errorf("could not unpack Go: %v", err)
		}
	} else {
		if err := untar(tmpPath, dir); err != nil {
			return "", fmt.Errorf("could not unpack Go: %v", err)
		}
	}
	if v := goVersionOf(bin); v == "" || !goVersionAtLeast(v, goVersion) {
		return "", fmt.Errorf("the Go just downloaded does not report version %s or newer", goVersion)
	}
	line("Go " + goVersion + " downloaded.")
	return bin, nil
}

// unzip extracts a zip file into dir, refusing entries that
// would escape it.
func unzip(src, dir string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		if strings.Contains(f.Name, "..") {
			return fmt.Errorf("the archive holds an unsafe path: %s", f.Name)
		}
		p := filepath.Join(dir, f.Name)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		out.Close()
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// untar extracts a gzipped tar file into dir, refusing entries
// that would escape it.
func untar(src, dir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.Contains(hdr.Name, "..") {
			return fmt.Errorf("the archive holds an unsafe path: %s", hdr.Name)
		}
		p := filepath.Join(dir, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			out.Close()
			if err != nil {
				return err
			}
		}
	}
}

// ---------------------------------------------------------------------------
// PostgreSQL on macOS and Windows
// ---------------------------------------------------------------------------

// postgresHome is where the fetched PostgreSQL lives: under
// the install directory, beside the binary and its .env.
func postgresHome(installDir string) string {
	return filepath.Join(installDir, "postgres")
}

// findPostgresBin finds the directory holding initdb (and the
// other PostgreSQL tools) under root: root/bin, or one level
// down when the archive unpacked into a single folder.
func findPostgresBin(root string) (string, error) {
	for _, cand := range []string{
		filepath.Join(root, "bin"),
	} {
		if _, err := os.Stat(filepath.Join(cand, "initdb"+exeSuffix())); err == nil {
			return cand, nil
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cand := filepath.Join(root, e.Name(), "bin")
		if _, err := os.Stat(filepath.Join(cand, "initdb"+exeSuffix())); err == nil {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no PostgreSQL tools found under %s", root)
}

// exeSuffix is ".exe" on Windows, "" elsewhere.
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// pgBin returns the full path of a PostgreSQL tool in binDir.
func pgBin(binDir, tool string) string {
	return filepath.Join(binDir, tool+exeSuffix())
}

// pgReady reports whether a PostgreSQL server answers on
// localhost:5432, using pg_isready from binDir when it is
// there, or the one on PATH.
func pgReady(binDir string) bool {
	ready := "pg_isready"
	if binDir != "" {
		if _, err := os.Stat(pgBin(binDir, "pg_isready")); err == nil {
			ready = pgBin(binDir, "pg_isready")
		}
	}
	cmd := exec.Command(ready, "-h", "localhost", "-p", "5432", "-q")
	return cmd.Run() == nil
}

// runPG runs a PostgreSQL tool with args, returning its
// combined output and error.
func runPG(binDir, tool string, args ...string) (string, error) {
	path := tool
	if binDir != "" {
		path = pgBin(binDir, tool)
	}
	cmd := exec.Command(path, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// startServer starts the server with pg_ctl. The server inherits
// the handles pg_ctl was given and keeps them open for as long
// as it runs, so reading pg_ctl's output through a pipe, the way
// runPG does, never reaches the end on Windows. The output goes
// to a file instead, and the ends of that file and of the
// server's log are the error text when the start fails.
func startServer(binDir, dataDir, logDir string) error {
	outPath := filepath.Join(logDir, "pg_ctl.log")
	logPath := filepath.Join(logDir, "postgres.log")
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(pgBin(binDir, "pg_ctl"), "-D", dataDir, "-l", logPath, "start")
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		var said []string
		for _, p := range []string{outPath, logPath} {
			if data, readErr := os.ReadFile(p); readErr == nil && len(data) > 0 {
				said = append(said, strings.TrimSpace(lastLines(string(data), 5)))
			}
		}
		return fmt.Errorf("%v (%s)", err, strings.Join(said, "\n"))
	}
	return nil
}

// randomPassword returns 24 random hex characters, the way
// setup.sh generates the role password.
func randomPassword() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ensurePostgres makes sure a PostgreSQL server is running on
// this machine and that the evesynapse role and database exist
// in it, and returns the DATABASE_URL to write into .env. When
// a local PostgreSQL is already there it is used as it is;
// otherwise the EnterpriseDB binaries are fetched, unpacked
// under the install directory, and a server is started from
// them. The password is generated here, never asked for.
func ensurePostgres(ctx context.Context, a *answers, line func(string)) (string, error) {
	binDir := ""
	if _, err := exec.LookPath("psql"); err == nil {
		binDir = "" // the tools on PATH
	}
	if pgReady(binDir) {
		line("PostgreSQL is already running on this machine; using it.")
	} else {
		var err error
		binDir, err = fetchPostgres(ctx, a.installDir, line)
		if err != nil {
			return "", err
		}
		if err := startPostgres(binDir, a.installDir, line); err != nil {
			return "", err
		}
	}
	password, err := randomPassword()
	if err != nil {
		return "", fmt.Errorf("could not make a database password: %v", err)
	}
	// The superuser is "postgres" on a server this installer
	// started, and on most packaged installs; a PostgreSQL the
	// operator installed another way may use their own login
	// as the superuser instead, so that is the fallback.
	// Windows names the login in USERNAME, not USER.
	superusers := []string{"postgres"}
	for _, name := range []string{"USER", "USERNAME"} {
		if u := os.Getenv(name); u != "" && !slices.Contains(superusers, u) {
			superusers = append(superusers, u)
		}
	}
	var lastErr error
	for _, su := range superusers {
		url, err := createLocalDB(binDir, su, password)
		if err == nil {
			return url, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// createLocalDB creates the evesynapse role and database in
// the local server, connecting as superuser su, and returns
// the DATABASE_URL. The server's local connections are trusted
// (the data directory initdb creates here listens only on
// localhost), so no superuser password is needed; the role
// password is set on the role itself.
func createLocalDB(binDir, su, password string) (string, error) {
	// -d postgres: psql otherwise opens a database named after su,
	// and only the postgres superuser has one.
	if out, err := runPG(binDir, "psql", "-h", "localhost", "-p", "5432", "-U", su, "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-q", "-c",
		"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'evesynapse') THEN CREATE ROLE evesynapse LOGIN PASSWORD '"+password+"'; ELSE ALTER ROLE evesynapse PASSWORD '"+password+"'; END IF; END $$;"); err != nil {
		// PostgreSQL can quote the statement in its error, and
		// this text is what people paste into bug reports.
		return "", fmt.Errorf("could not create the evesynapse database role as %s: %v (%s)", su, err, strings.ReplaceAll(out, password, "***"))
	}
	out, err := runPG(binDir, "psql", "-h", "localhost", "-p", "5432", "-U", su, "-d", "postgres", "-tAc", "SELECT 1 FROM pg_database WHERE datname = 'evesynapse'")
	if err != nil || !strings.Contains(out, "1") {
		if out, err := runPG(binDir, "createdb", "-h", "localhost", "-p", "5432", "-U", su, "-O", "evesynapse", "evesynapse"); err != nil {
			return "", fmt.Errorf("could not create the evesynapse database: %v (%s)", err, out)
		}
	}
	return "postgres://evesynapse:" + password + "@localhost:5432/evesynapse?sslmode=disable", nil
}

// fetchPostgres downloads the EnterpriseDB PostgreSQL binaries
// for this machine and unpacks them under the install
// directory, returning the directory holding the tools.
func fetchPostgres(ctx context.Context, installDir string, line func(string)) (string, error) {
	url, err := postgresEDBURLForThisMachine()
	if err != nil {
		return "", err
	}
	home := postgresHome(installDir)
	if bin, err := findPostgresBin(home); err == nil {
		line("PostgreSQL " + postgresMajorVersion + " is already downloaded; using it.")
		return bin, nil
	}
	line("Downloading PostgreSQL " + postgresMajorVersion + " for " + platformName() + "...")
	tmp, err := os.CreateTemp("", "evesynapse-postgres-*.zip")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	// EnterpriseDB publishes no checksum file for the binaries
	// zips, so this download is checked by what it unpacks to:
	// the tools have to be there and initdb has to run. The
	// download itself rides over TLS from get.enterprisedb.com.
	if err := downloadFile(ctx, url, tmpPath, "", nil); err != nil {
		return "", fmt.Errorf("could not download PostgreSQL %s: %v", postgresMajorVersion, err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return "", err
	}
	if err := unzip(tmpPath, home); err != nil {
		return "", fmt.Errorf("could not unpack PostgreSQL: %v", err)
	}
	bin, err := findPostgresBin(home)
	if err != nil {
		return "", fmt.Errorf("the PostgreSQL download did not hold its tools: %v", err)
	}
	line("PostgreSQL " + postgresMajorVersion + " downloaded.")
	return bin, nil
}

// startPostgres initialises a data directory under the install
// directory (when there is not one already) and starts the
// server from the fetched tools.
func startPostgres(binDir, installDir string, line func(string)) error {
	dataDir := filepath.Join(postgresHome(installDir), "data")
	if _, err := os.Stat(filepath.Join(dataDir, "PG_VERSION")); err != nil {
		line("Setting up the local PostgreSQL data directory...")
		// Without -U the superuser is named after the login that
		// runs the installer, and there is no "postgres".
		if out, err := runPG(binDir, "initdb", "-D", dataDir, "-U", "postgres", "-E", "UTF8", "--auth=trust"); err != nil {
			return fmt.Errorf("initdb failed: %v (%s)", err, out)
		}
	}
	if pgReady(binDir) {
		return nil
	}
	line("Starting PostgreSQL...")
	if err := startServer(binDir, dataDir, postgresHome(installDir)); err != nil {
		return fmt.Errorf("PostgreSQL did not start: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if pgReady(binDir) {
			line("PostgreSQL is running.")
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("PostgreSQL did not answer within 30 seconds; see %s", filepath.Join(postgresHome(installDir), "postgres.log"))
}

// ---------------------------------------------------------------------------
// Starting the app on macOS and Windows
// ---------------------------------------------------------------------------

// launchdPlist is the launchd job that runs EveSynapse at
// login on macOS: the binary, in the install directory, kept
// running, logging beside the binary.
func launchdPlist(binPath, installDir string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("\t<key>Label</key><string>app.evesynapse</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n\t\t<string>" + xmlEscape(binPath) + "</string>\n\t</array>\n")
	b.WriteString("\t<key>WorkingDirectory</key><string>" + xmlEscape(installDir) + "</string>\n")
	b.WriteString("\t<key>RunAtLoad</key><true/>\n")
	b.WriteString("\t<key>KeepAlive</key><true/>\n")
	b.WriteString("\t<key>StandardOutPath</key><string>" + xmlEscape(filepath.Join(installDir, "evesynapse.log")) + "</string>\n")
	b.WriteString("\t<key>StandardErrorPath</key><string>" + xmlEscape(filepath.Join(installDir, "evesynapse.log")) + "</string>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

// xmlEscape escapes a string for a plist value.
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
	return r.Replace(s)
}

// startLocalApp starts EveSynapse on macOS or Windows and sets
// it up to start at login, so the install ends with the site
// answering. When the login setup does not work, the app is
// still started now and the warning says how to run it by
// hand: the install never ends with the app not running and
// nothing said about it.
func startLocalApp(a *answers, binPath string, line func(string)) error {
	switch runtime.GOOS {
	case "darwin":
		agents, err := os.UserHomeDir()
		if err != nil {
			return startNow(a, binPath, line, "could not find the home directory for the login item")
		}
		plistDir := filepath.Join(agents, "Library", "LaunchAgents")
		plistPath := filepath.Join(plistDir, "app.evesynapse.plist")
		if err := os.MkdirAll(plistDir, 0o755); err != nil {
			return startNow(a, binPath, line, "could not create the login item folder")
		}
		if err := os.WriteFile(plistPath, []byte(launchdPlist(binPath, a.installDir)), 0o644); err != nil {
			return startNow(a, binPath, line, "could not write the login item")
		}
		if out, err := runCmd("launchctl", "load", plistPath); err != nil {
			return startNow(a, binPath, line, "the login item did not load ("+strings.TrimSpace(out)+")")
		}
		line("EveSynapse starts at login (launchd).")
		return nil
	case "windows":
		task := "EveSynapse"
		quoted := "\"" + binPath + "\""
		if out, err := runCmd("schtasks", "/create", "/tn", task, "/tr", quoted, "/sc", "onlogon", "/rl", "limited", "/f"); err != nil {
			return startNow(a, binPath, line, "the logon task did not create ("+strings.TrimSpace(out)+")")
		}
		if out, err := runCmd("schtasks", "/run", "/tn", task); err != nil {
			return startNow(a, binPath, line, "the logon task did not start ("+strings.TrimSpace(out)+")")
		}
		line("EveSynapse starts at logon (scheduled task).")
		return nil
	}
	return fmt.Errorf("starting the app here is not supported on %s", runtime.GOOS)
}

// startNow starts the app in the background right now, detached
// from the installer, and records how to run it by hand as the
// warning for the done screen. The app reads the .env beside
// the binary (or in its working directory), so it starts in
// the install directory.
func startNow(a *answers, binPath string, line func(string), why string) error {
	// No context: the install's own ends with the install, and
	// the app has to outlive it.
	cmd := exec.Command(binPath)
	cmd.Dir = a.installDir
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("EveSynapse did not start: %v (%s)", err, why)
	}
	// Detach: the installer's exit must not take the app with it.
	go func() { _ = cmd.Wait() }()
	a.startWarning = "EveSynapse was started just now, but it is not set to start at login (" + why + "). Run it by hand with: " + binPath
	line("EveSynapse started. " + a.startWarning)
	return nil
}

// checkFetchNetwork reports whether the installer can reach
// the hosts it fetches Go and PostgreSQL from. A machine with
// no network cannot be provisioned, and that is said up front
// rather than halfway through the install.
func checkFetchNetwork(ctx context.Context) error {
	return probeFetchHosts(ctx, http.DefaultClient,
		"https://go.dev/dl/", "https://get.enterprisedb.com/postgresql/")
}

// probeFetchHosts asks each host for its download directory
// with a GET and closes the body unread: only the answer
// matters, not the page. A HEAD is not used because go.dev
// answers it 405, and an exact 200 is not required because
// the EnterpriseDB directory answers 403. Any answer below
// 500 proves the host is reachable; the real download paths
// are checked when they are fetched.
func probeFetchHosts(ctx context.Context, client *http.Client, urls ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, url := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("could not reach %s: %v", url, err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			return fmt.Errorf("%s answered %s", url, resp.Status)
		}
	}
	return nil
}

// needsFetchNetwork reports whether this install will need the
// network to fetch something: the release (download source), a
// PostgreSQL the machine does not already run, or a Go the
// machine does not already have new enough (build source).
func needsFetchNetwork(a *answers) bool {
	if a.source == sourceDownload {
		return true
	}
	if a.dbLocal && !a.hasLocalPG {
		return true
	}
	if a.source == sourceBuild && systemGo() == "" {
		return true
	}
	return false
}
