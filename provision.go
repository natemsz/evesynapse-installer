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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	if goos == "windows" {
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
	if goos == "windows" {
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
// A test replaces it, like runCmd.
var runPG = func(binDir, tool string, args ...string) (string, error) {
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
	// Appended to, not emptied: a server from an earlier try may
	// still hold the file open.
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(pgBin(binDir, "pg_ctl"), "-D", dataDir, "-l", logPath, "start")
	cmd.Stdout = out
	cmd.Stderr = out
	detach(cmd)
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
		a.claimPostgres()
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
	var lastErr error
	for _, su := range localSuperusers() {
		url, created, err := createLocalDB(binDir, su, password)
		if created {
			a.madeDatabase = true
			_ = a.writeRecord() // written again at the end
		}
		if err == nil {
			return url, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// localSuperusers are the names to try as the local server's
// superuser. It is "postgres" on a server this installer started,
// and on most packaged installs; a PostgreSQL the operator
// installed another way may use their own login instead. Windows
// names the login in USERNAME, not USER.
func localSuperusers() []string {
	superusers := []string{"postgres"}
	for _, name := range []string{"USER", "USERNAME"} {
		if u := os.Getenv(name); u != "" && !slices.Contains(superusers, u) {
			superusers = append(superusers, u)
		}
	}
	return superusers
}

// createLocalDB creates the evesynapse role and database in
// the local server, connecting as superuser su, and returns
// the DATABASE_URL. The server's local connections are trusted
// (the data directory initdb creates here listens only on
// localhost), so no superuser password is needed; the role
// password is set on the role itself.
func createLocalDB(binDir, su, password string) (conn string, created bool, err error) {
	// -d postgres: psql otherwise opens a database named after su,
	// and only the postgres superuser has one.
	if out, err := runPG(binDir, "psql", "-h", "localhost", "-p", "5432", "-U", su, "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-q", "-c",
		"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'evesynapse') THEN CREATE ROLE evesynapse LOGIN PASSWORD '"+password+"'; ELSE ALTER ROLE evesynapse PASSWORD '"+password+"'; END IF; END $$;"); err != nil {
		// PostgreSQL can quote the statement in its error, and
		// this text is what people paste into bug reports.
		return "", false, fmt.Errorf("could not create the evesynapse database role as %s: %v (%s)", su, err, strings.ReplaceAll(out, password, "***"))
	}
	out, err := runPG(binDir, "psql", "-h", "localhost", "-p", "5432", "-U", su, "-d", "postgres", "-tAc", "SELECT 1 FROM pg_database WHERE datname = 'evesynapse'")
	if err != nil || !strings.Contains(out, "1") {
		if out, err := runPG(binDir, "createdb", "-h", "localhost", "-p", "5432", "-U", su, "-O", "evesynapse", "evesynapse"); err != nil {
			return "", false, fmt.Errorf("could not create the evesynapse database: %v (%s)", err, out)
		}
		created = true
	}
	return "postgres://evesynapse:" + password + "@localhost:5432/evesynapse?sslmode=disable", created, nil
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
// login on macOS: the start script, in the install directory,
// kept running, logging beside the script.
func launchdPlist(script, installDir string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("\t<key>Label</key><string>app.evesynapse</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n\t\t<string>" + xmlEscape(script) + "</string>\n\t</array>\n")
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

// startLocalApp starts EveSynapse on macOS or Windows through its
// start script, so the install ends with the site answering. With
// autostart on, the login item runs the same script. When that
// can't be set up, the app is still started now and the warning
// says how to run it by hand: the install never ends with the app
// not running and nothing said about it.
func startLocalApp(ctx context.Context, a *answers, binPath string, line func(string)) error {
	script, err := writeStartScript(a, binPath)
	if err != nil {
		return fmt.Errorf("could not write the start script: %v", err)
	}
	a.startScript = script
	warn := func(s string) {
		a.startWarning = strings.TrimSpace(a.startWarning + " " + s)
		line(s)
	}
	if err := addLauncher(a, script); err != nil {
		warn("To start EveSynapse, open " + script + ". Its launcher could not be made: " + err.Error() + ".")
	} else {
		a.hasLauncher = true
	}
	started := false
	if a.autostart {
		if started, err = addLoginItem(script); err != nil {
			a.autostart = false
			warn("EveSynapse is not set to start at login: " + err.Error() + ".")
		} else {
			line("EveSynapse starts at login.")
		}
	} else if err := removeLoginItem(); err != nil {
		warn("EveSynapse still starts at login: " + err.Error() + ".")
	}
	if !started {
		if err := startNow(script); err != nil {
			return err
		}
	}
	if err := waitHealthy(ctx, a.siteURL()+"/healthz", healthWait); err != nil {
		warn(err.Error() + " See: " + filepath.Join(a.installDir, "evesynapse.log"))
	}
	return nil
}

// startScriptName is the start script's file name. macOS runs a
// .command file on a double click, and opens a .sh in an editor.
func startScriptName() string {
	if goos == "windows" {
		return "start-evesynapse.cmd"
	}
	return "start-evesynapse.command"
}

// writeStartScript writes the script that starts EveSynapse, and
// before it the PostgreSQL under the install directory when the
// app's database is that one. Nothing else starts that server
// again after a restart. What the app prints goes to a log beside
// it.
func writeStartScript(a *answers, binPath string) (string, error) {
	home := postgresHome(a.installDir)
	startPG := false
	if _, err := os.Stat(filepath.Join(home, "data", "PG_VERSION")); err == nil {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(binPath), ".env"))
		if err != nil {
			return "", err
		}
		startPG = isLocalDatabase(parseEnv(string(data))["DATABASE_URL"])
	}
	// Paths are written relative to the script, so a folder name
	// in any alphabet stays out of it.
	quote := quoteSh
	if goos == "windows" {
		quote = quoteCmd
	}
	path := func(p string) string {
		if r, err := filepath.Rel(a.installDir, p); err == nil {
			p = r
			if goos != "windows" {
				p = "./" + r
			}
		}
		return quote(p)
	}
	pgCtl := ""
	if startPG {
		binDir, err := findPostgresBin(home)
		if err != nil {
			return "", err
		}
		pgCtl = path(pgBin(binDir, "pg_ctl")) + " -D " + path(filepath.Join(home, "data"))
	}
	pgLog := path(filepath.Join(home, "postgres.log"))

	var lines []string
	eol := "\n"
	if goos == "windows" {
		eol = "\r\n"
		lines = append(lines,
			"@echo off",
			"rem Starts EveSynapse, and its PostgreSQL when the installer set one up.",
			"title EveSynapse",
			`cd /d "%~dp0"`,
			"rem The Start menu entry opens the site too, at once or when it answers.",
			`if "%~1"=="open" curl -sfo nul `+a.siteURL()+`/healthz && start "" `+a.siteURL()+`/ && exit /b`,
			`if "%~1"=="open" start "" /b cmd /c "curl -sfo nul --retry 60 --retry-delay 1 --retry-connrefused `+a.siteURL()+`/healthz && start `+a.siteURL()+`/"`)
		if startPG {
			lines = append(lines, pgCtl+" status >nul 2>&1 || "+pgCtl+" -l "+pgLog+" start")
		}
		lines = append(lines,
			"echo EveSynapse is at "+a.siteURL()+".",
			"echo Close this window to stop it.",
			path(binPath)+" > evesynapse.log 2>&1")
	} else {
		lines = append(lines,
			"#!/bin/sh",
			"# Starts EveSynapse, and its PostgreSQL when the installer set one up.",
			`cd "$(dirname "$0")" || exit 1`,
			"# In a terminal the app prints there, and to its log otherwise.",
			"[ -t 1 ] || exec > evesynapse.log 2>&1")
		if startPG {
			lines = append(lines, pgCtl+" status >/dev/null 2>&1 || "+pgCtl+" -l "+pgLog+" start")
		}
		lines = append(lines, "exec "+path(binPath))
	}
	script := filepath.Join(a.installDir, startScriptName())
	if err := os.WriteFile(script, []byte(strings.Join(lines, eol)+eol), 0o755); err != nil {
		return "", err
	}
	return script, nil
}

// quoteCmd quotes a path for a Windows batch file, where a percent
// sign starts a variable even inside quotes.
func quoteCmd(p string) string { return `"` + strings.ReplaceAll(p, "%", "%%") + `"` }

// quoteSh quotes a path for a shell script.
func quoteSh(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }

// isLocalDatabase reports whether a connection string points at
// this machine's PostgreSQL on its usual port.
func isLocalDatabase(databaseURL string) bool {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return u.Port() == "" || u.Port() == "5432"
	}
	return false
}

// runKey lists what Windows starts when this account signs in. A
// scheduled task is no replacement: making one needs admin rights,
// and by default it doesn't start on battery and is stopped when
// the power cord is pulled and after three days.
const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

// loginItem is the name of the entry under runKey, and of the
// scheduled task that installer 1.0.4 and earlier made instead.
const loginItem = "EveSynapse"

// removeLoginTask takes away the scheduled task of an earlier
// installer.
func removeLoginTask() error {
	if _, err := runCmd("schtasks", "/query", "/tn", loginItem); err != nil {
		return nil // there is none
	}
	if out, err := runCmd("schtasks", "/delete", "/tn", loginItem, "/f"); err != nil {
		return fmt.Errorf("the EveSynapse task in Task Scheduler could not be removed (%s)", out)
	}
	return nil
}

// launchAgentPath is the macOS login item's file.
func launchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", "app.evesynapse.plist"), nil
}

// addLoginItem makes script run at every login. launchd also runs
// it at once, and started says so.
func addLoginItem(script string) (started bool, err error) {
	switch goos {
	case "darwin":
		plist, err := launchAgentPath()
		if err != nil {
			return false, err
		}
		if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
			return false, err
		}
		// An earlier install's job has to go before this one loads.
		_, _ = runCmd("launchctl", "unload", plist)
		if err := os.WriteFile(plist, []byte(launchdPlist(script, filepath.Dir(script))), 0o644); err != nil {
			return false, err
		}
		if out, err := runCmd("launchctl", "load", plist); err != nil {
			return false, fmt.Errorf("the login item did not load (%s)", out)
		}
		return true, nil
	case "windows":
		// A task that can't be removed only starts a second copy,
		// which ends when it finds the address taken.
		_ = removeLoginTask()
		if out, err := runCmd("reg", "add", runKey, "/v", loginItem, "/t", "REG_SZ", "/d", startCommand(script), "/f"); err != nil {
			return false, fmt.Errorf("Windows did not accept the startup entry (%s)", out)
		}
		return false, nil
	}
	return false, fmt.Errorf("starting at login is not supported on %s", goos)
}

// removeLoginItem takes away the login item an earlier install
// made, if there is one.
func removeLoginItem() error {
	switch goos {
	case "darwin":
		plist, err := launchAgentPath()
		if err != nil {
			return err
		}
		if _, err := os.Stat(plist); err != nil {
			return nil // there is none
		}
		_, _ = runCmd("launchctl", "unload", plist)
		return os.Remove(plist)
	case "windows":
		if _, err := runCmd("reg", "query", runKey, "/v", loginItem); err == nil {
			if out, err := runCmd("reg", "delete", runKey, "/v", loginItem, "/f"); err != nil {
				return fmt.Errorf("the startup entry could not be removed (%s)", out)
			}
		}
		return removeLoginTask()
	}
	return nil
}

// launcherPath is what a person opens EveSynapse with: a shortcut in the
// account's Start menu on Windows, and an app in its Applications folder
// on macOS, where Spotlight finds it.
func launcherPath() (string, error) {
	if goos == "windows" {
		dir, err := os.UserConfigDir() // %AppData%
		return filepath.Join(dir, "Microsoft", "Windows", "Start Menu", "Programs", "EveSynapse.lnk"), err
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Applications", "EveSynapse.app"), err
}

// addLauncher makes the launcher. It opens the site, and first runs the
// start script when the site does not answer.
func addLauncher(a *answers, script string) error {
	path, err := launcherPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if goos == "windows" {
		return saveShortcut(path, script, "open")
	}
	if err := removeLauncher(); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("another program is in %s", path)
	}
	if err := os.MkdirAll(filepath.Join(path, "Contents", "MacOS"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(path, "Contents", "Info.plist"), []byte(launcherPlist), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "Contents", "MacOS", "EveSynapse"), []byte(launcherScript(script, a.siteURL())), 0o755)
}

// launcherID tells the installer's app from another one of that name.
const launcherID = "app.evesynapse.launcher"

// launcherPlist describes the macOS app. Without the list of processors,
// macOS takes a script for an Intel program and asks to install Rosetta.
const launcherPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key><string>` + launcherID + `</string>
	<key>CFBundleName</key><string>EveSynapse</string>
	<key>CFBundleExecutable</key><string>EveSynapse</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>LSArchitecturePriority</key><array><string>arm64</string><string>x86_64</string></array>
	<key>LSUIElement</key><true/>
</dict>
</plist>
`

// launcherScript is the macOS app's program. The start script opens in
// Terminal, and closing that window stops EveSynapse.
func launcherScript(script, site string) string {
	return `#!/bin/sh
# Opens EveSynapse, and starts it first when it is not running.
site=` + quoteSh(site) + `
if ! curl -sfo /dev/null "$site/healthz"; then
	open ` + quoteSh(script) + `
	curl -sfo /dev/null --retry 60 --retry-delay 1 --retry-connrefused "$site/healthz" || exit 1
fi
open "$site/"
`
}

// removeLauncher takes the launcher away, if this installer made one.
func removeLauncher() error {
	path, err := launcherPath()
	if err != nil {
		return err
	}
	if goos != "windows" {
		plist, _ := os.ReadFile(filepath.Join(path, "Contents", "Info.plist"))
		if !strings.Contains(string(plist), launcherID) {
			return nil
		}
	}
	return removeAll(path)
}

// startCommand is the Windows command line that runs script in a
// minimized window of its own, named EveSynapse. The folder and the
// script are given apart, so no quotes have to go inside quotes.
func startCommand(script string) string {
	return `cmd.exe /c start "EveSynapse" /min /d "` + filepath.Dir(script) + `" cmd /c ` + filepath.Base(script)
}

// startNow runs the start script in the background, apart from the
// installer and its window, so neither takes the app with it.
func startNow(script string) error {
	cmd := startScriptCmd(script)
	cmd.Dir = filepath.Dir(script)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("EveSynapse did not start: %v", err)
	}
	return cmd.Process.Release()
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
