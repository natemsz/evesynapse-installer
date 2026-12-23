// What a run of the installer does on a machine that already has
// EveSynapse: update it, repair it, or take it away.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type action int

const (
	actInstall action = iota // a new install, or an update of this one
	actRepair
	actUninstall
)

const serviceUnit = "/etc/systemd/system/evesynapse.service"

// manageQuestion and manageOptions are what a run asks first when
// EveSynapse is already here. The options are in action order, and
// moving it, which is a repair in another folder, comes last.
func (a *answers) manageQuestion() string { return "EveSynapse is installed in " + a.installDir + "." }

const moveChoice = int(actUninstall) + 1

func (a *answers) manageOptions() []string {
	options := []string{
		"Update it, or change its settings",
		"Repair it",
		"Uninstall it",
	}
	switch {
	case !a.canMove():
	case inSharedFolder(a.installDir):
		options = append(options, "Move it to a folder of its own (recommended)")
	default:
		options = append(options, "Move it to another folder")
	}
	return options
}

// uninstallOptions are the ways out of an uninstall. The first keeps
// everything a later install can pick up again.
func uninstallOptions() []string {
	return []string{
		"Uninstall, and keep my settings and database (recommended)",
		"Uninstall, and delete my settings and database",
		"Cancel",
	}
}

const deleteWarning = "This deletes your settings and database for good."

// chooseAction applies --repair, --uninstall, --delete-data and --move.
func (a *answers) chooseAction(repair, uninstall, deleteData, move bool) error {
	switch {
	case !repair && !uninstall && !deleteData && !move:
		return nil
	case repair && uninstall || move && (repair || uninstall):
		return errors.New("choose one of --repair, --uninstall and --move")
	case deleteData && !uninstall:
		return errors.New("--delete-data goes with --uninstall")
	case !a.installed:
		return fmt.Errorf("EveSynapse was not found in %s. Run this in the folder it is in", a.installDir)
	}
	switch {
	case move:
		dir := os.Getenv(installDirVar)
		if dir == "" {
			dir = newInstallDir()
		}
		if err := a.setMoveTo(dir); err != nil {
			return err
		}
		a.prepareRepair()
	case repair:
		a.prepareRepair()
	default:
		a.action, a.deleteData = actUninstall, deleteData
	}
	a.given["action"] = true
	return nil
}

// verb is the word for what this run does, for "The ... stopped at".
func (a *answers) verb() string {
	if a.moveTo != "" {
		return "move"
	}
	switch a.action {
	case actRepair:
		return "repair"
	case actUninstall:
		return "uninstall"
	}
	return "install"
}

// doing is the title while it runs.
func (a *answers) doing() string {
	if a.moveTo != "" {
		return "Moving EveSynapse..."
	}
	switch a.action {
	case actRepair:
		return "Repairing EveSynapse..."
	case actUninstall:
		return "Uninstalling EveSynapse..."
	}
	return "Installing EveSynapse..."
}

// doneTitle is the title of the last screen.
func (a *answers) doneTitle() string {
	switch {
	case a.action == actUninstall:
		return "EveSynapse is uninstalled."
	case a.action == actRepair && a.startWarning != "":
		return "The " + a.verb() + " is done, but EveSynapse does not answer yet."
	case a.moveTo != "":
		return "Moved. EveSynapse is at " + a.siteURL() + "."
	case a.action == actRepair:
		return "Repaired. EveSynapse is at " + a.siteURL() + "."
	}
	return "Done. EveSynapse is at " + a.siteURL() + "."
}

// managedNotes are the lines under doneTitle after a repair or an
// uninstall.
func (a *answers) managedNotes() []string {
	notes := slices.Clone(a.notes)
	if a.action == actRepair {
		if a.moveTo != "" {
			notes = append([]string{"The program, your settings and your database are now in " + a.moveTo + "."}, notes...)
		} else if len(notes) == 0 {
			notes = append(notes, "Nothing was wrong with your settings or database.")
		}
		notes = append(notes, "The program was installed again, and file permissions were reset.")
		if !isLinux() {
			notes = append(notes, a.startNote())
		}
	}
	return notes
}

// ---------------------------------------------------------------------------
// Finding the install
// ---------------------------------------------------------------------------

// installRecord remembers what an install was, and what it made. An
// uninstall may delete only what the installer made.
type installRecord struct {
	Dir       string `json:"dir"`
	SourceDir string `json:"source_dir,omitempty"` // the checkout, when built from one
	Autostart bool   `json:"autostart"`
	Postgres  bool   `json:"postgres"` // the postgres folder in Dir
	Database  bool   `json:"database"` // the evesynapse role and database
}

// recordDir is the folder of the record: the account's on macOS and
// Windows, where the installer can be run from any folder.
var recordDir = func() (string, error) {
	if isLinux() {
		return "/var/lib/evesynapse-installer", nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "evesynapse-installer"), err
}

func recordPath() (string, error) {
	dir, err := recordDir()
	return filepath.Join(dir, "install.json"), err
}

func readRecord() (installRecord, bool) {
	var rec installRecord
	path, err := recordPath()
	if err != nil {
		return rec, false
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.Dir == "" {
		return installRecord{}, false
	}
	return rec, true
}

func (a *answers) writeRecord() error {
	rec := installRecord{Dir: a.installDir, SourceDir: a.builtFrom, Autostart: a.autostart, Postgres: a.madePostgres, Database: a.madeDatabase}
	if a.source == sourceDownload {
		rec.SourceDir = ""
	} else if a.source == sourceBuild {
		rec.SourceDir = a.sourceDir
	}
	path, err := recordPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// holdsInstall reports whether dir is an EveSynapse install. The
// installer runs in whatever folder it was downloaded to, so a .env
// or a postgres folder, which many projects have, is no proof.
func holdsInstall(dir string) bool {
	if isFile(filepath.Join(dir, startScriptName())) {
		return true
	}
	if validateSourceDir(dir) == nil {
		return false // a developer's checkout, with its own .env
	}
	if isFile(filepath.Join(dir, exeName())) {
		return true
	}
	env := filepath.Join(dir, ".env")
	if !isFile(env) {
		env = findMisnamedEnv(dir)
	}
	return ourSettings(env) && isInstallerDatabase(readSettings(env)["DATABASE_URL"])
}

// holdsParts reports whether anything of an install is left in a
// folder that is known to be one.
func holdsParts(dir string) bool {
	return holdsInstall(dir) || isFile(filepath.Join(dir, ".env")) || findMisnamedEnv(dir) != "" ||
		isFile(filepath.Join(postgresHome(dir), "data", "PG_VERSION"))
}

// installDirVar is the setting that names the folder of a new install,
// or with --move the one to move to.
const installDirVar = "EVESYNAPSE_INSTALL_DIR"

// newInstallDir is where a new install on macOS or Windows goes. On
// Windows that is the folder for programs one account installs, and on
// macOS the one for what programs keep. The app writes its settings and
// updates itself there, which Program Files and Applications allow only
// with admin rights.
func newInstallDir() string {
	if goos == "windows" {
		if dir, err := os.UserCacheDir(); err == nil { // %LocalAppData%
			return filepath.Join(dir, "Programs", "EveSynapse")
		}
	} else if dir, err := os.UserConfigDir(); err == nil { // ~/Library/Application Support
		return filepath.Join(dir, "EveSynapse")
	}
	cwd, _ := os.Getwd()
	return cwd
}

// inSharedFolder reports whether dir is one the person keeps other
// things in. Earlier installers installed wherever they were run.
func inSharedFolder(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	return dir == home || filepath.Dir(dir) == home && slices.Contains([]string{"Downloads", "Desktop", "Documents"}, filepath.Base(dir))
}

// setInstallDir puts a new install in a folder the person names.
func (a *answers) setInstallDir(dir string) error {
	dir = cleanDir(dir)
	switch {
	case isLinux():
		return fmt.Errorf("on Linux the folder is always %s", a.installDir)
	case dir == a.installDir:
		return nil
	case a.installed:
		return fmt.Errorf("EveSynapse is in %s already. Use --move to move it", a.installDir)
	}
	if err := freeFolder(dir); err != nil {
		return err
	}
	a.installDir = dir
	return nil
}

func cleanDir(dir string) string { return filepath.Clean(expandPath(strings.TrimSpace(dir))) }

// freeFolder reports what keeps EveSynapse from going into dir.
func freeFolder(dir string) error {
	switch {
	case !filepath.IsAbs(dir):
		return errors.New("enter the full path of the folder")
	case holdsInstall(dir):
		return fmt.Errorf("there is an EveSynapse in %s. Run the installer in that folder to update or repair it", dir)
	case isFile(filepath.Join(dir, ".env")):
		return fmt.Errorf("another program keeps its settings in %s. Choose an empty folder", dir)
	}
	return canWriteIn(dir)
}

// canWriteIn reports whether this account can put files in dir, or
// make it when it isn't there yet.
func canWriteIn(dir string) error {
	for {
		fi, err := os.Stat(dir)
		if err == nil && !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
		if err == nil {
			f, err := os.CreateTemp(dir, ".evesynapse-*")
			if err != nil {
				return fmt.Errorf("this account can't write in %s", dir)
			}
			f.Close()
			return os.Remove(f.Name())
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return fmt.Errorf("there is no %s", dir)
		}
		dir = parent
	}
}

// findInstall sets installed, and what the earlier install chose and
// made. On macOS and Windows an install in installDir comes first, then
// the one the installer remembers.
func (a *answers) findInstall() {
	rec, ok := readRecord()
	if isLinux() {
		a.installed = isFile(serviceUnit) || holdsParts(a.installDir)
	} else {
		if ok && !holdsInstall(a.installDir) && holdsParts(rec.Dir) {
			a.installDir = rec.Dir
		}
		a.installed = holdsInstall(a.installDir) || ok && rec.Dir == a.installDir && holdsParts(a.installDir)
	}
	recorded := ok && a.installed && rec.Dir == a.installDir
	if recorded {
		a.autostart = rec.Autostart
		a.madePostgres, a.madeDatabase = rec.Postgres, rec.Database
		if validateSourceDir(rec.SourceDir) == nil {
			a.builtFrom = rec.SourceDir
		}
	}
	if !isLinux() && a.installed && a.builtFrom == "" && validateSourceDir(a.installDir) == nil {
		// Installed inside a checkout: its own .env isn't the app's.
		a.builtFrom = a.installDir
	}
	if a.installed && !recorded {
		a.guessMade()
	}
	if isLinux() && isFile(serviceUnit) && hasSystemd() {
		out, _ := runCmd("systemctl", "is-enabled", "evesynapse")
		a.autostart = out != "disabled"
	}
}

// guessMade fills in what the installer made for an install older than
// the record: the folder it unpacks PostgreSQL to, and a database
// with a password of the kind only the installer makes.
func (a *answers) guessMade() {
	conn := a.connection()
	a.madeDatabase = false
	if isInstallerDatabase(conn) {
		u, _ := url.Parse(conn)
		password, _ := u.User.Password()
		a.madeDatabase = generatedPassword.MatchString(password)
	}
	home := postgresHome(a.installDir)
	fi, err := os.Stat(filepath.Join(home, "pgsql"))
	a.madePostgres = err == nil && fi.IsDir() || a.madeDatabase && isFile(filepath.Join(home, "postgres.log"))
}

// generatedPassword is what setup.sh and randomPassword make.
var generatedPassword = regexp.MustCompile(`^([0-9a-f]{24}|[0-9a-f]{48})$`)

// madeThisDatabase reports whether the installer made the database a
// connection string names. Someone can make one of the same name.
func (a *answers) madeThisDatabase(conn string) bool {
	return a.madeDatabase && isInstallerDatabase(conn)
}

// claimPostgres makes the postgres folder the installer's, when there
// is none yet. It is remembered at once, so a run that fails later
// still knows it.
func (a *answers) claimPostgres() {
	if _, err := os.Lstat(postgresHome(a.installDir)); errors.Is(err, fs.ErrNotExist) {
		a.madePostgres = true
		_ = a.writeRecord() // the end of the install writes it again, and says so when it can't
	}
}

// connection is the DATABASE_URL in the settings file, also while
// that has the wrong name.
func (a *answers) connection() string {
	env := a.envPath()
	if !isFile(env) {
		env = findMisnamedEnv(filepath.Dir(env))
	}
	if conn := readSettings(env)["DATABASE_URL"]; conn != templateDatabaseURL {
		return conn
	}
	return ""
}

// binaryPath is where the installed program is.
func (a *answers) binaryPath() string {
	if a.builtFrom != "" {
		return filepath.Join(a.builtFrom, "bin", exeName())
	}
	return filepath.Join(a.installDir, exeName())
}

// envPath is where the installed program's settings are.
func (a *answers) envPath() string { return filepath.Join(filepath.Dir(a.binaryPath()), ".env") }

// ---------------------------------------------------------------------------
// Stopping
// ---------------------------------------------------------------------------

// stopLocalApp stops the EveSynapse of this install on macOS and
// Windows. Windows won't replace a program that is running, and the
// new one needs the old one's address.
func stopLocalApp(a *answers) error {
	switch goos {
	case "darwin":
		// launchd would start it again.
		if plist, err := launchAgentPath(); err == nil && isFile(plist) {
			_, _ = runCmd("launchctl", "unload", plist)
		}
		// The app keeps its process number beside itself while it
		// runs. Left over from a crash, it can be another program's.
		running := func() string {
			data, err := os.ReadFile(filepath.Join(filepath.Dir(a.binaryPath()), "evesynapse.pid"))
			if err != nil {
				return ""
			}
			pid := strings.TrimSpace(string(data))
			if processName(pid) != "evesynapse" {
				return ""
			}
			return pid
		}
		if pid := running(); pid != "" {
			_, _ = runCmd("kill", pid)
		}
		for deadline := time.Now().Add(20 * time.Second); running() != ""; time.Sleep(500 * time.Millisecond) {
			if time.Now().After(deadline) {
				return errors.New("EveSynapse is still running. Quit it, then run this again")
			}
		}
	case "windows":
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"$p = @(Get-Process | Where-Object Path -eq $env:EVESYNAPSE_EXE); if ($p) { $p | Stop-Process -Force -ErrorAction Stop; $p | Wait-Process -Timeout 20 -ErrorAction Stop }; exit 0")
		cmd.Env = append(os.Environ(), "EVESYNAPSE_EXE="+a.binaryPath())
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("EveSynapse is still running (%s). Close it, then run this again", strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// stopLocalPostgres stops the PostgreSQL under the install directory.
// Its files must not be touched while it runs.
func stopLocalPostgres(installDir string) error {
	home := postgresHome(installDir)
	dataDir := filepath.Join(home, "data")
	pid, err := postgresPID(dataDir)
	if pid == "" || err != nil {
		return err
	}
	if binDir, err := findPostgresBin(home); err == nil {
		_, _ = runPG(binDir, "pg_ctl", "-D", dataDir, "-m", "fast", "-w", "stop")
	}
	if pid, _ = postgresPID(dataDir); pid != "" {
		// Its own tools are gone or damaged.
		if goos == "windows" {
			_, _ = runCmd("taskkill", "/PID", pid, "/T", "/F")
		} else {
			_, _ = runCmd("kill", "-INT", pid)
		}
	}
	for deadline := time.Now().Add(30 * time.Second); pid != ""; time.Sleep(500 * time.Millisecond) {
		if pid, err = postgresPID(dataDir); err != nil {
			return err
		}
		if pid != "" && time.Now().After(deadline) {
			return errors.New("PostgreSQL is still running. Restart this computer, then run this again")
		}
	}
	return nil
}

// postgresPID is the process number of the PostgreSQL that has
// dataDir open, or "" when none does. The file is left over after a
// crash, and can name another program by then.
func postgresPID(dataDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, "postmaster.pid"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	pid, _, _ := strings.Cut(string(data), "\n")
	pid = strings.TrimSpace(pid)
	if !strings.HasPrefix(processName(pid), "postgres") {
		return "", nil
	}
	return pid, nil
}

// processName is the program a process runs, or "".
func processName(pid string) string {
	if n, err := strconv.Atoi(pid); err != nil || n <= 0 {
		return ""
	}
	if goos == "windows" {
		out, _ := runCmd("tasklist", "/FI", "PID eq "+pid, "/FO", "CSV", "/NH")
		name, _, _ := strings.Cut(strings.TrimPrefix(out, `"`), `"`)
		return strings.ToLower(name)
	}
	out, _ := runCmd("ps", "-p", pid, "-o", "comm=")
	return filepath.Base(out)
}

// ---------------------------------------------------------------------------
// Repair
// ---------------------------------------------------------------------------

// prepareRepair answers the questions of an install from what is
// here, so a repair asks only for what got lost.
func (a *answers) prepareRepair() {
	a.action = actRepair
	a.given = maps.Clone(a.given)
	if a.existingEnvAt == "" && !isLinux() {
		// It may be there, and closed to this account.
		for _, p := range []string{a.envPath(), a.envPath() + ".txt"} {
			if isFile(p) {
				_ = resetPermissions(p)
			}
		}
		delete(a.edits, "ADDR") // a new install's, set when nothing was found
		a.detectExisting()
	}
	if a.builtFrom != "" {
		a.source, a.sourceDir = sourceBuild, a.builtFrom
		a.given["source"], a.given["sourceDir"] = true, true
	} else if !a.given["source"] {
		a.source = sourceDownload
		a.given["source"] = true
	}
	a.given["autostart"] = true
	if a.existingEnvAt != "" {
		for _, k := range []string{"clientID", "clientSecret", "callback", "contact"} {
			a.given[k] = true
		}
	}
	if a.databaseURL == "" && a.hasOwnDatabase() {
		a.dbLocal = true
		a.given["databaseURL"] = true
	}
}

// hasOwnDatabase reports whether the database an earlier install
// made is still on this machine.
func (a *answers) hasOwnDatabase() bool {
	if !isLinux() {
		return a.madePostgres && isFile(filepath.Join(postgresHome(a.installDir), "data", "PG_VERSION"))
	}
	if os.Geteuid() != 0 {
		return false // a dry run, which can't look
	}
	out, err := runCmd("su", "postgres", "-c", `psql -tAc "SELECT 1 FROM pg_database WHERE datname = 'evesynapse'"`)
	return err == nil && out == "1"
}

// repairFirst puts right what an install over the old one would trip
// over or leave alone. What it changed goes into the notes.
func repairFirst(ctx context.Context, a *answers, log func(string)) error {
	note := func(s string) {
		a.notes = append(a.notes, s)
		log(s)
	}
	if !isLinux() {
		if err := stopLocalApp(a); err != nil {
			return err
		}
		items := a.localItems()
		if wrong := findMisnamedEnv(filepath.Dir(a.envPath())); wrong != "" {
			items = append(items, wrong)
		}
		if err := resetPermissions(items...); err != nil {
			return err
		}
	}
	if !isFile(a.binaryPath()) {
		note("The program was missing.")
	}
	if isLinux() && hasSystemd() && !isFile(serviceUnit) {
		note("The service was missing.")
	}
	if err := repairEnvFile(a.envPath(), note); err != nil {
		return err
	}
	if err := repairDatabase(ctx, a, log, note); err != nil {
		return err
	}
	if a.existingEnvAt != "" {
		blockers, _ := a.reviewProblems()
		for _, b := range blockers {
			note(b)
		}
	}
	return nil
}

// restoreEnvName gives a misnamed settings file its name back, and
// returns the name it had.
func restoreEnvName(path string) (string, error) {
	if isFile(path) {
		return "", nil
	}
	wrong := findMisnamedEnv(filepath.Dir(path))
	if wrong == "" {
		return "", nil
	}
	return filepath.Base(wrong), os.Rename(wrong, path)
}

// repairEnvFile puts the settings file back under its name and in a
// form the app can read. The file as it was stays beside it.
func repairEnvFile(path string, note func(string)) error {
	was, err := restoreEnvName(path)
	if err != nil {
		return err
	}
	if was != "" {
		note("The settings file was named " + was + ".")
	}
	if !isFile(path) {
		note("The settings file was missing. The new one has a new token key, so every character has to sign in again.")
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text, fixed := repairEnv(string(data))
	for _, f := range fixed {
		note(f)
	}
	for key, value := range parseEnv(text) {
		if s, ok := settingFor(key); ok {
			if err := s.validate(value); err != nil {
				note("Check " + key + " in the settings: " + err.Error() + ".")
			}
		}
	}
	if text == string(data) {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	backup := path + envBackupMark + time.Now().Format("2006-01-02-150405")
	if err := replaceFile(backup, data, fi.Mode().Perm()); err != nil {
		return err
	}
	return replaceFile(path, []byte(text), fi.Mode().Perm())
}

// envBackupMark is what a repair adds to the name of the settings
// file it keeps, before the time.
const envBackupMark = ".before-repair-"

// envBackups are the settings files repairs have kept.
func envBackups(env string) []string {
	entries, _ := os.ReadDir(filepath.Dir(env))
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), filepath.Base(env)+envBackupMark) {
			out = append(out, filepath.Join(filepath.Dir(env), e.Name()))
		}
	}
	return out
}

// oldProgramMark is what the app adds to the name of the program it
// replaces when it updates itself on Windows.
const oldProgramMark = ".old"

// localItems are the files and folders an install makes on macOS and
// Windows. The folder they are in can be the person's Downloads, so
// nothing else in it is ever touched.
func (a *answers) localItems() []string {
	env := a.envPath()
	items := append([]string{
		a.binaryPath(), a.binaryPath() + oldProgramMark, env,
		filepath.Join(a.installDir, startScriptName()),
		filepath.Join(a.installDir, "evesynapse.log"),
		filepath.Join(filepath.Dir(a.binaryPath()), "evesynapse.pid"),
	}, envBackups(env)...)
	if a.madePostgres {
		items = append(items, postgresHome(a.installDir))
	}
	return items
}

// ---------------------------------------------------------------------------
// Moving
// ---------------------------------------------------------------------------

const moveHelp = "The program, your settings and your database move there. Other files stay where they are."

// canMove reports whether the install here can go to another folder.
// On Linux it has one place, and a build from source is in its checkout.
func (a *answers) canMove() bool { return !isLinux() && a.installed && a.builtFrom == "" }

// setMoveTo chooses the folder to move the install to.
func (a *answers) setMoveTo(dir string) error {
	dir = cleanDir(dir)
	switch {
	case isLinux():
		return fmt.Errorf("on Linux the folder is always %s", a.installDir)
	case !a.canMove():
		return errors.New("an EveSynapse built from source stays with its checkout")
	case dir == a.installDir:
		return fmt.Errorf("EveSynapse is in %s already", dir)
	}
	if err := freeFolder(dir); err != nil {
		return err
	}
	for _, item := range a.localItems() {
		if _, err := os.Lstat(filepath.Join(dir, filepath.Base(item))); err == nil {
			return fmt.Errorf("there is a %s in %s already. Choose an empty folder", filepath.Base(item), dir)
		}
	}
	a.moveTo = dir
	return nil
}

// moveInstall moves what an install made to a.moveTo, and nothing else
// that is in its folder. When it can't move all of it, it leaves all of
// it where it was. The repair after it sets up starting again.
func moveInstall(a *answers, log func(string)) error {
	if err := stopLocalApp(a); err != nil {
		return err
	}
	if a.madePostgres {
		if err := stopLocalPostgres(a.installDir); err != nil {
			return err
		}
	}
	if _, err := restoreEnvName(a.envPath()); err != nil {
		return err
	}
	var items []string
	for _, item := range a.localItems() {
		if _, err := os.Lstat(item); err == nil {
			items = append(items, item)
		}
	}
	if err := resetPermissions(items...); err != nil {
		return err
	}
	if err := os.MkdirAll(a.moveTo, 0o755); err != nil {
		return err
	}
	move := moveByName
	if !sameDisk(a.installDir, a.moveTo) {
		log("Copying to another disk, which can take a few minutes...")
		move = moveByCopy
	}
	if err := move(items, a.moveTo); err != nil {
		_ = os.Remove(a.moveTo) // only when empty
		return fmt.Errorf("EveSynapse could not be moved, and is still in %s: %v", a.installDir, err)
	}
	log("Moved EveSynapse from " + a.installDir + " to " + a.moveTo + ".")
	old := a.installDir
	a.installDir = a.moveTo
	removeOwnFolder(old)
	return a.writeRecord()
}

// sameDisk reports whether a file can go from one folder to the other
// by its name alone.
func sameDisk(from, to string) bool {
	f, err := os.CreateTemp(from, ".evesynapse-*")
	if err != nil {
		return false
	}
	f.Close()
	there := filepath.Join(to, filepath.Base(f.Name()))
	if os.Rename(f.Name(), there) != nil {
		os.Remove(f.Name())
		return false
	}
	os.Remove(there)
	return true
}

func moveByName(items []string, to string) error {
	for i, item := range items {
		if err := onceReleased(func() error { return os.Rename(item, filepath.Join(to, filepath.Base(item))) }); err != nil {
			for _, moved := range items[:i] {
				if back := os.Rename(filepath.Join(to, filepath.Base(moved)), moved); back != nil {
					err = errors.Join(err, back)
				}
			}
			return err
		}
	}
	return nil
}

func moveByCopy(items []string, to string) error {
	var made []string
	for _, item := range items {
		there := filepath.Join(to, filepath.Base(item))
		made = append(made, there)
		fi, err := os.Stat(item)
		if err == nil && fi.IsDir() {
			err = os.CopyFS(there, os.DirFS(item))
		} else if err == nil {
			err = copyFile(item, there, fi.Mode().Perm())
		}
		if err == nil {
			err = resetPermissions(there)
		}
		if err != nil {
			return errors.Join(err, removeAll(made...))
		}
	}
	return removeAll(items...)
}

// removeOwnFolder removes a folder an install was in when it is empty.
// One without EveSynapse in its name can be the person's Downloads.
func removeOwnFolder(dir string) {
	if strings.Contains(strings.ToLower(filepath.Base(dir)), "evesynapse") {
		_ = os.Remove(dir)
	}
}

// resetPermissions gives the account back its own files.
func resetPermissions(paths ...string) error {
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue // not there, or what it points to isn't ours
		}
		if goos == "windows" {
			_, _ = runCmd("attrib", "-R", p)
			if f, err := os.OpenFile(p, os.O_RDWR, 0); err == nil {
				f.Close()
				continue // it works, however it is set
			}
			if fi.IsDir() {
				_, _ = runCmd("attrib", "-R", filepath.Join(p, "*"), "/S", "/D")
			}
			if out, err := runCmd("icacls", p, "/reset", "/T", "/C", "/L", "/Q"); err != nil {
				return fmt.Errorf("the permissions of %s could not be reset (%s). Run the installer as administrator once", p, out)
			}
			continue
		}
		if out, err := runCmd("chmod", "-R", "u+rwX", p); err != nil {
			me, _ := runCmd("id", "-un")
			return fmt.Errorf("%s belongs to another account (%s). Run this in Terminal, then repair again: sudo chown -R %s %s", p, out, me, quoteSh(p))
		}
		// PostgreSQL won't start when others can read its data, and
		// the settings hold secrets.
		closed := p
		if data := filepath.Join(p, "data"); isFile(filepath.Join(data, "PG_VERSION")) {
			closed = data
		} else if !ourSettings(p) {
			continue
		}
		if out, err := runCmd("chmod", "-R", "go-rwx", closed); err != nil {
			return fmt.Errorf("the permissions of %s could not be reset (%s)", closed, out)
		}
	}
	return nil
}

// repairDatabase makes sure the app can reach its database. One this
// installer made gets a new password and connection when the old one
// doesn't work. Its data stays. Any other is only tried.
func repairDatabase(ctx context.Context, a *answers, log, note func(string)) error {
	conn := a.connection()
	if conn == "" && !a.dbLocal {
		return nil // a database given in this run
	}
	ours := conn == "" || a.madeThisDatabase(conn) || !isLinux() && isInstallerDatabase(conn) && a.hasOwnDatabase()

	binDir := ""
	if ours && isLinux() {
		_, _ = runCmd("systemctl", "start", "postgresql")
	}
	if ours && !isLinux() {
		var err error
		if binDir, err = repairLocalPostgres(ctx, a, log, note); err != nil {
			return err
		}
	}
	if conn != "" {
		err := tryDatabase(binDir, conn)
		if err == nil {
			return nil
		}
		if !ours {
			note("Your database did not answer: " + err.Error() + ".")
			if isInstallerDatabase(conn) {
				note("To give it a new password, run the installer again, choose to update, and set DATABASE_URL to PostgreSQL on this machine.")
			}
			return nil
		}
	}
	if a.hasOwnDatabase() {
		note("The database has a new password, because the old one did not work. Your data is still there.")
	} else {
		note("The database was missing. The new one is empty.")
	}
	if isLinux() {
		a.dbLocal = true // setup.sh does the rest
		return nil
	}
	made, err := ensurePostgres(ctx, a, log)
	if err != nil {
		return fmt.Errorf("could not set up PostgreSQL: %v", err)
	}
	a.dbLocal, a.databaseURL = false, made
	return nil
}

// repairLocalPostgres gets the PostgreSQL under the install directory
// running again, when there is one: damaged tools are taken away to be
// fetched again, and a data folder PostgreSQL can't use is set aside.
// It returns the folder of the tools.
func repairLocalPostgres(ctx context.Context, a *answers, log, note func(string)) (string, error) {
	home := postgresHome(a.installDir)
	if _, err := os.Stat(home); err != nil || !a.madePostgres {
		return "", nil
	}
	dataDir := filepath.Join(home, "data")
	if entries, err := os.ReadDir(dataDir); err == nil && len(entries) > 0 && !isFile(filepath.Join(dataDir, "PG_VERSION")) {
		if err := stopLocalPostgres(a.installDir); err != nil {
			return "", err
		}
		aside := dataDir + damagedMark + time.Now().Format("2006-01-02-150405")
		if err := onceReleased(func() error { return os.Rename(dataDir, aside) }); err != nil {
			return "", err
		}
		note("The database folder was damaged. It is kept as " + aside + ".")
	}
	binDir, err := findPostgresBin(home)
	if err == nil {
		err = checkPostgresTools(binDir)
	}
	if err != nil {
		note("PostgreSQL had files missing.")
		if err := stopLocalPostgres(a.installDir); err != nil {
			return "", err
		}
		// The tools come in a folder of their own, beside the data.
		if err := removeAll(filepath.Join(home, "pgsql")); err != nil {
			return "", err
		}
		if binDir, err = fetchPostgres(ctx, a.installDir, log); err != nil {
			return "", err
		}
	}
	if isFile(filepath.Join(dataDir, "PG_VERSION")) {
		pid, err := postgresPID(dataDir)
		if err != nil {
			return "", err
		}
		if pid == "" && pgReady(binDir) {
			return "", errors.New("another PostgreSQL is using port 5432, so the one with your data can't start. Stop the other one, then repair again")
		}
		if pid == "" {
			if err := startPostgres(binDir, a.installDir, log); err != nil {
				return "", err
			}
		}
	}
	return binDir, nil
}

// damagedMark is what a repair adds to the name of a database folder
// it sets aside, before the time.
const damagedMark = "-damaged-"

// checkPostgresTools runs the tools the installer and the start
// script need, and looks for the files a new database is made from.
func checkPostgresTools(binDir string) error {
	for _, tool := range []string{"postgres", "initdb", "pg_ctl", "pg_isready", "psql", "createdb"} {
		if out, err := runPG(binDir, tool, "--version"); err != nil {
			return fmt.Errorf("%s: %v (%s)", tool, err, out)
		}
	}
	if found, _ := filepath.Glob(filepath.Join(filepath.Dir(binDir), "share", "*", "postgres.bki")); len(found) > 0 {
		return nil
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(binDir), "share", "postgres.bki"))
	return err
}

// isInstallerDatabase reports whether a connection string is the one
// this installer writes: its own role and database, on this machine.
func isInstallerDatabase(conn string) bool {
	u, err := url.Parse(conn)
	return err == nil && isLocalDatabase(conn) && u.User.Username() == "evesynapse" && u.Path == "/evesynapse"
}

// tryDatabase signs in to a database. Without psql on this machine
// there is nothing to try it with, and it passes.
func tryDatabase(binDir, conn string) error {
	u, err := url.Parse(conn)
	if err != nil {
		return errors.New("its address can't be read")
	}
	psql := "psql"
	if binDir != "" {
		psql = pgBin(binDir, "psql")
	} else if !commandAvailable(psql) {
		return nil
	}
	password, _ := u.User.Password()
	if u.User != nil {
		u.User = url.User(u.User.Username())
	}
	cmd := exec.Command(psql, "-w", "-d", u.String(), "-tAc", "SELECT 1")
	// The password stays out of the command line, which every
	// account on the machine can read.
	cmd.Env = append(os.Environ(), "PGPASSWORD="+password, "PGCONNECT_TIMEOUT=10")
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(strings.TrimSpace(lastLines(string(out), 2)))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Uninstall
// ---------------------------------------------------------------------------

// uninstallSteps is the progress list of an uninstall.
func uninstallSteps(a *answers) []installStep {
	steps := []installStep{{name: "Stopping EveSynapse"}}
	if a.deleteData {
		steps = append(steps, installStep{name: "Deleting your settings and database"})
	}
	return append(steps, installStep{name: "Removing the program"})
}

// runUninstall takes EveSynapse off this machine. Only files an
// install made are removed.
func runUninstall(a *answers, step func(int), log func(string)) error {
	run := uninstallLocal
	if isLinux() {
		run = uninstallLinux
	}
	done := 0
	return run(a, func() { done++; step(done) }, func(s string) {
		a.notes = append(a.notes, s)
		log(s)
	})
}

func uninstallLinux(a *answers, next func(), note func(string)) error {
	if hasSystemd() && isFile(serviceUnit) {
		if out, err := runCmd("systemctl", "disable", "--now", "evesynapse"); err != nil {
			return fmt.Errorf("the service did not stop (%s)", out)
		}
	}
	next()
	env := a.envPath()
	if _, err := restoreEnvName(env); err != nil {
		return err
	}
	if a.deleteData {
		if err := dropDatabase(a, note); err != nil {
			return err
		}
		if err := removeAll(append(envBackups(env), env)...); err != nil {
			return err
		}
		next()
	}
	items := []string{serviceUnit, a.binaryPath(), filepath.Join(a.installDir, ".evesynapse.new"), "/var/cache/evesynapse"}
	for _, link := range []string{"/usr/bin/evesynapse", "/usr/local/bin/evesynapse"} {
		if to, err := os.Readlink(link); err == nil && to == a.binaryPath() {
			items = append(items, link)
		}
	}
	if err := removeAll(items...); err != nil {
		return err
	}
	if hasSystemd() {
		_, _ = runCmd("systemctl", "daemon-reload")
		_, _ = runCmd("systemctl", "reset-failed", "evesynapse")
	}
	// The settings are readable by the service's group, which goes
	// with its account, and another group can get the same number.
	for _, p := range append(envBackups(env), env) {
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if err := os.Chown(p, 0, 0); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o600); err != nil {
			return err
		}
	}
	if _, err := runCmd("id", "evesynapse"); err == nil {
		if out, err := runCmd("userdel", "evesynapse"); err != nil {
			note("The evesynapse account is still here (" + out + ").")
		}
	}
	if err := finishUninstall(a, note); err != nil {
		return err
	}
	if a.madeDatabase {
		note("PostgreSQL itself is still installed, because other programs may use it.")
	}
	next()
	return nil
}

func uninstallLocal(a *answers, next func(), note func(string)) error {
	if err := stopLocalApp(a); err != nil {
		return err
	}
	if err := removeLoginItem(); err != nil {
		return err
	}
	if err := removeLauncher(); err != nil {
		return err
	}
	next()
	home, env := postgresHome(a.installDir), a.envPath()
	if _, err := restoreEnvName(env); err != nil {
		return err
	}
	if a.deleteData && !a.madePostgres {
		// It is in a PostgreSQL that was here before. Otherwise it goes
		// with the folder, and a server that answers is somebody else's.
		if err := dropDatabase(a, note); err != nil {
			return err
		}
	}
	if a.madePostgres {
		if err := stopLocalPostgres(a.installDir); err != nil {
			return err
		}
	}
	if a.deleteData {
		items := envBackups(env)
		if ourSettings(env) {
			items = append(items, env)
		} else if isFile(env) {
			note(env + " was left alone, because it does not look like EveSynapse's.")
		}
		if a.madePostgres {
			items = append(items, filepath.Join(home, "data"))
			entries, _ := os.ReadDir(home)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "data"+damagedMark) {
					items = append(items, filepath.Join(home, e.Name()))
				}
			}
		}
		if err := removeAll(items...); err != nil {
			return err
		}
		next()
	}
	items := []string{
		a.binaryPath(),
		a.binaryPath() + oldProgramMark,
		filepath.Join(a.installDir, startScriptName()),
		filepath.Join(a.installDir, "evesynapse.log"),
		filepath.Join(filepath.Dir(a.binaryPath()), "evesynapse.pid"),
	}
	if a.madePostgres {
		items = append(items, filepath.Join(home, "pgsql"), filepath.Join(home, "pg_ctl.log"), filepath.Join(home, "postgres.log"))
	}
	if cache, err := os.UserCacheDir(); err == nil {
		items = append(items, filepath.Join(cache, "evesynapse-installer"))
	}
	if err := removeAll(items...); err != nil {
		return err
	}
	if a.madePostgres {
		_ = os.Remove(home) // only when empty
	}
	if err := finishUninstall(a, note); err != nil {
		return err
	}
	next()
	return nil
}

// finishUninstall says what was kept, and removes the install
// directory when nothing is left in it. The record goes with the
// data: it is what a later install finds the data by.
func finishUninstall(a *answers, note func(string)) error {
	if a.deleteData {
		dir, err := recordDir()
		if err != nil {
			return err
		}
		if err := removeAll(dir); err != nil {
			return err
		}
	} else {
		kept := false
		if isFile(a.envPath()) {
			kept = true
			note("Your settings are still in " + a.envPath() + ".")
		}
		if a.hasOwnDatabase() {
			kept = true
			if isLinux() {
				note("Your database is still in PostgreSQL.")
			} else {
				note("Your database is still in " + filepath.Join(postgresHome(a.installDir), "data") + ".")
			}
		} else if !isLinux() && a.madeThisDatabase(a.connection()) {
			kept = true
			note("Your database is still in the PostgreSQL that was on this machine before.")
		}
		if kept {
			note("To use them again, run the installer again.")
			if err := a.writeRecord(); err != nil {
				note("Run it in " + a.installDir + ", because that folder could not be remembered: " + err.Error() + ".")
			}
		}
	}
	removeOwnFolder(a.installDir)
	if a.deleteData && isLinux() {
		if _, err := os.Stat(a.installDir); err == nil {
			note("Files the installer did not make are still in " + a.installDir + ".")
		}
	}
	return nil
}

// dropDatabase deletes the database this installer made in a
// PostgreSQL it doesn't run itself. Any other database is left alone.
func dropDatabase(a *answers, note func(string)) error {
	conn := a.connection()
	if conn == "" {
		note("There were no settings to find the database with, so it was left alone.")
		return nil
	}
	if !a.madeThisDatabase(conn) {
		note("The installer did not make your database, so it was left alone.")
		return nil
	}
	if isLinux() {
		_, _ = runCmd("systemctl", "start", "postgresql")
		for _, sql := range []string{"DROP DATABASE IF EXISTS evesynapse", "DROP ROLE IF EXISTS evesynapse"} {
			if out, err := runCmd("su", "postgres", "-c", `psql -q -v ON_ERROR_STOP=1 -c "`+sql+`"`); err != nil {
				return fmt.Errorf("the database could not be deleted (%s)", out)
			}
		}
		return nil
	}
	said := ""
	for _, su := range localSuperusers() {
		out, err := runPG("", "psql", "-w", "-h", "localhost", "-p", "5432", "-U", su, "-d", "postgres", "-q", "-v", "ON_ERROR_STOP=1",
			"-c", "DROP DATABASE IF EXISTS evesynapse", "-c", "DROP ROLE IF EXISTS evesynapse")
		if err == nil {
			return nil
		}
		said = out
	}
	return fmt.Errorf("the database could not be deleted (%s)", said)
}

// removeAll deletes each path.
func removeAll(paths ...string) error {
	for _, p := range paths {
		if err := onceReleased(func() error { return os.RemoveAll(p) }); err != nil {
			return fmt.Errorf("could not remove %s: %v", p, err)
		}
	}
	return nil
}
