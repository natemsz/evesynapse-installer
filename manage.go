// What a run of the installer does on a machine that already has
// EveSynapse: update it, repair it, or take it away.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
// EveSynapse is already here. The options are in action order.
func (a *answers) manageQuestion() string { return "EveSynapse is installed in " + a.installDir + "." }

func manageOptions() []string {
	return []string{
		"Update it, or change its settings",
		"Repair it",
		"Uninstall it",
	}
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

// chooseAction applies --repair, --uninstall and --delete-data.
func (a *answers) chooseAction(repair, uninstall, deleteData bool) error {
	switch {
	case !repair && !uninstall && !deleteData:
		return nil
	case repair && uninstall:
		return errors.New("choose --repair or --uninstall, not both")
	case deleteData && !uninstall:
		return errors.New("--delete-data goes with --uninstall")
	case !a.installed:
		return fmt.Errorf("EveSynapse was not found in %s. Run this in the folder it is in", a.installDir)
	}
	if repair {
		a.prepareRepair()
	} else {
		a.action, a.deleteData = actUninstall, deleteData
	}
	a.given["action"] = true
	return nil
}

// verb is the word for what this run does, for "The ... stopped at".
func (a *answers) verb() string {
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
		return "The repair is done, but EveSynapse does not answer yet."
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
		if len(notes) == 0 {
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

// installRecord remembers an install on macOS and Windows, where the
// installer can be run from any folder.
type installRecord struct {
	Dir       string `json:"dir"`
	SourceDir string `json:"source_dir,omitempty"` // the checkout, when built from one
	Autostart bool   `json:"autostart"`
}

func recordPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "evesynapse-installer", "install.json"), nil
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

func writeRecord(rec installRecord) error {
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

// holdsInstall reports whether dir has any part of an install, so
// one with a part missing is found too. The settings file of a
// source checkout is a developer's own and doesn't count.
func holdsInstall(dir string) bool {
	if isFile(filepath.Join(dir, startScriptName())) || isFile(filepath.Join(postgresHome(dir), "data", "PG_VERSION")) {
		return true
	}
	if validateSourceDir(dir) == nil {
		return false
	}
	return isFile(filepath.Join(dir, exeName())) || hasSettings(filepath.Join(dir, ".env")) || findMisnamedEnv(dir) != ""
}

// findInstall sets installed, and what the earlier install chose.
// On macOS and Windows the folder the installer runs in comes first,
// then the one it remembers.
func (a *answers) findInstall() {
	if isLinux() {
		a.installed = holdsInstall(a.installDir) || isFile(serviceUnit)
		if isFile(serviceUnit) && hasSystemd() {
			out, _ := runCmd("systemctl", "is-enabled", "evesynapse")
			a.autostart = out != "disabled"
		}
		return
	}
	rec, ok := readRecord()
	if ok && !holdsInstall(a.installDir) && holdsInstall(rec.Dir) {
		a.installDir = rec.Dir
	}
	a.installed = holdsInstall(a.installDir)
	if ok && a.installed && rec.Dir == a.installDir {
		a.autostart = rec.Autostart
		if validateSourceDir(rec.SourceDir) == nil {
			a.builtFrom = rec.SourceDir
		}
	}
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
	switch runtime.GOOS {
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
			if name, _ := runCmd("ps", "-p", pid, "-o", "comm="); filepath.Base(name) != "evesynapse" {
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
func stopLocalPostgres(installDir string) error {
	home := postgresHome(installDir)
	dataDir := filepath.Join(home, "data")
	binDir, err := findPostgresBin(home)
	if err != nil {
		return nil
	}
	if _, err := runPG(binDir, "pg_ctl", "-D", dataDir, "status"); err != nil {
		return nil // it isn't running
	}
	if out, err := runPG(binDir, "pg_ctl", "-D", dataDir, "-m", "fast", "-w", "stop"); err != nil {
		return fmt.Errorf("PostgreSQL did not stop (%s)", out)
	}
	return nil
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
		return isFile(filepath.Join(postgresHome(a.installDir), "data", "PG_VERSION"))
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
	if err := os.WriteFile(path+".before-repair", data, fi.Mode().Perm()); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), fi.Mode().Perm())
}

// localItems are the files and folders an install makes on macOS and
// Windows. The folder they are in can be the person's Downloads, so
// nothing else in it is ever touched.
func (a *answers) localItems() []string {
	env := a.envPath()
	items := []string{
		a.binaryPath(), env, env + ".before-repair",
		filepath.Join(a.installDir, startScriptName()),
		filepath.Join(a.installDir, "evesynapse.log"),
		filepath.Join(filepath.Dir(a.binaryPath()), "evesynapse.pid"),
		postgresHome(a.installDir),
	}
	return slices.DeleteFunc(items, func(p string) bool {
		_, err := os.Lstat(p)
		return err != nil
	})
}

// resetPermissions gives the account back its own files.
func resetPermissions(paths ...string) error {
	for _, p := range paths {
		if runtime.GOOS == "windows" {
			_, _ = runCmd("attrib", "-R", p)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				_, _ = runCmd("attrib", "-R", filepath.Join(p, "*"), "/S", "/D")
			}
			if out, err := runCmd("icacls", p, "/reset", "/T", "/C", "/Q"); err != nil {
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
		} else if !hasSettings(p) {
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
	conn := ""
	if data, err := os.ReadFile(a.envPath()); err == nil {
		conn = parseEnv(string(data))["DATABASE_URL"]
	}
	if conn == templateDatabaseURL {
		conn = ""
	}
	if conn == "" && !a.dbLocal {
		return nil // a database given in this run
	}
	ours := conn == "" || isInstallerDatabase(conn)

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
	if _, err := os.Stat(home); err != nil {
		return "", nil
	}
	dataDir := filepath.Join(home, "data")
	if entries, err := os.ReadDir(dataDir); err == nil && len(entries) > 0 && !isFile(filepath.Join(dataDir, "PG_VERSION")) {
		aside := dataDir + "-damaged-" + time.Now().Format("2006-01-02-150405")
		if err := os.Rename(dataDir, aside); err != nil {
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
		// The tools come in a folder of their own, beside the data.
		if err := os.RemoveAll(filepath.Join(home, "pgsql")); err != nil {
			return "", fmt.Errorf("the damaged PostgreSQL could not be removed: %v", err)
		}
		if binDir, err = fetchPostgres(ctx, a.installDir, log); err != nil {
			return "", err
		}
	}
	if isFile(filepath.Join(dataDir, "PG_VERSION")) && !pgReady(binDir) {
		if err := startPostgres(binDir, a.installDir, log); err != nil {
			return "", err
		}
	}
	return binDir, nil
}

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
	u.User = url.User(u.User.Username())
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
	if a.deleteData {
		if err := dropDatabase(a, note); err != nil {
			return err
		}
		if err := removeAll(env, env+".before-repair"); err != nil {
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
	for _, p := range []string{env, env + ".before-repair"} {
		if isFile(p) {
			if err := os.Chown(p, 0, 0); err != nil {
				return err
			}
			if err := os.Chmod(p, 0o600); err != nil {
				return err
			}
		}
	}
	if _, err := runCmd("id", "evesynapse"); err == nil {
		if out, err := runCmd("userdel", "evesynapse"); err != nil {
			note("The evesynapse account is still here (" + out + ").")
		}
	}
	keptNote(a, note)
	note("PostgreSQL is still installed, because other programs may use it.")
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
	next()
	home, env := postgresHome(a.installDir), a.envPath()
	if a.deleteData {
		// A database in another PostgreSQL has to be dropped there.
		if !a.hasOwnDatabase() {
			if err := dropDatabase(a, note); err != nil {
				return err
			}
		}
	}
	if err := stopLocalPostgres(a.installDir); err != nil {
		return err
	}
	if a.deleteData {
		if err := removeAll(env, env+".before-repair", home); err != nil {
			return err
		}
		next()
	}
	items := []string{
		a.binaryPath(),
		filepath.Join(a.installDir, startScriptName()),
		filepath.Join(a.installDir, "evesynapse.log"),
		filepath.Join(filepath.Dir(a.binaryPath()), "evesynapse.pid"),
		filepath.Join(home, "pgsql"),
		filepath.Join(home, "pg_ctl.log"),
		filepath.Join(home, "postgres.log"),
	}
	if cache, err := os.UserCacheDir(); err == nil {
		items = append(items, filepath.Join(cache, "evesynapse-installer"))
	}
	if a.deleteData {
		if rec, err := recordPath(); err == nil {
			items = append(items, filepath.Dir(rec))
		}
	}
	if err := removeAll(items...); err != nil {
		return err
	}
	_ = os.Remove(home) // only when empty
	keptNote(a, note)
	next()
	return nil
}

// keptNote removes the install directory when nothing is left in it,
// and otherwise says what an uninstall that keeps the data kept.
func keptNote(a *answers, note func(string)) {
	if os.Remove(a.installDir) == nil {
		return
	}
	if a.deleteData {
		if isLinux() {
			note("Files the installer did not make are still in " + a.installDir + ".")
		}
		return
	}
	note("Your settings and database are still here. Run the installer again to use them.")
	note("The settings are in " + a.envPath() + ".")
}

// dropDatabase deletes the database this installer made in a
// PostgreSQL it doesn't run itself. Any other database is left alone.
func dropDatabase(a *answers, note func(string)) error {
	data, err := os.ReadFile(a.envPath())
	if err != nil {
		note("There were no settings to find the database with, so it was left alone.")
		return nil
	}
	if !isInstallerDatabase(parseEnv(string(data))["DATABASE_URL"]) {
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

// removeAll deletes each path, and waits a little for Windows to let
// go of the files of a program that just ended.
func removeAll(paths ...string) error {
	for _, p := range paths {
		var err error
		for range 10 {
			if err = os.RemoveAll(p); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			return fmt.Errorf("could not remove %s: %v", p, err)
		}
	}
	return nil
}
