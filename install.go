// The install itself: setup.sh (on Linux) or the local phases
// (elsewhere), then starting the service. Both interfaces drive
// it through installCallbacks, so the TUI and the plain mode
// show the same steps.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// installStep is one progress step: its plain-language name and
// the marker lines in setup.sh's output that say it is done. A
// step with no markers is driven by the installer's own phases.
type installStep struct {
	name    string
	markers []string
}

// installStepsFor is the progress list for this install. On
// Linux the app is installed by setup.sh, then the service is
// started. On macOS and Windows the installer provisions Go
// and PostgreSQL itself, gets the binary, writes the settings
// and starts the app, so the steps are the installer's own.
func installStepsFor(a *answers) []installStep {
	switch a.action {
	case actUninstall:
		return uninstallSteps(a)
	case actRepair:
		// The checks see to the database themselves.
		install := *a
		install.action, install.dbLocal = actInstall, false
		first := []installStep{{name: "Checking what needs repair"}}
		if a.moveTo != "" {
			first = []installStep{{name: "Moving EveSynapse"}, first[0]}
		}
		return append(first, installStepsFor(&install)...)
	}
	if !isLinux() {
		steps := []installStep{{name: "Getting EveSynapse"}}
		if a.dbLocal {
			steps = append(steps, installStep{name: "Setting up PostgreSQL"})
		}
		steps = append(steps,
			installStep{name: "Writing your settings"},
			installStep{name: "Starting EveSynapse"},
		)
		return steps
	}
	getting := installStep{name: "Downloading EveSynapse", markers: []string{"Verified EveSynapse"}}
	if a.source == sourceBuild {
		// The build prints "Building this checkout..." when it
		// starts; it is done when the binary is installed, so
		// this step carries no marker of its own and completes
		// when the next step's marker appears.
		getting = installStep{name: "Building EveSynapse from source"}
	}
	return []installStep{
		getting,
		{name: "Installing the app", markers: []string{"Installed the program to"}},
		{name: "Setting up the database", markers: []string{"PostgreSQL ready"}},
		{name: "Writing your settings", markers: []string{"Wrote "}},
		{name: "Installing the service", markers: []string{"Service installed"}},
		{name: "Starting EveSynapse"},
	}
}

// installCallbacks is how the install reports back: Step is
// called with the count of steps done so far, Line with every
// setup.sh output line (kept for the failure screen), and Log
// with a plain-language note from one of the installer's own
// phases.
type installCallbacks struct {
	Step func(done int)
	Line func(line string)
	Log  func(msg string)
}

// runInstall executes the install for a. It returns the full
// output (setup.sh's, plus the installer's own notes) for the
// failure screen, and an error naming the step that failed.
func runInstall(ctx context.Context, a *answers, cb installCallbacks) (string, error) {
	var out strings.Builder
	line := func(s string) {
		out.WriteString(s + "\n")
		if cb.Line != nil {
			cb.Line(s)
		}
	}
	log := func(s string) {
		line(s)
		if cb.Log != nil {
			cb.Log(s)
		}
	}
	steps := installStepsFor(a)
	step := func(done int) {
		if cb.Step != nil {
			cb.Step(done)
		}
	}

	// firstDone ends a step that comes before those of an install.
	firstDone := func() {
		step(1)
		all := step
		steps, step = steps[1:], func(done int) { all(done + 1) }
	}

	switch {
	case a.action == actUninstall:
		err := runUninstall(a, step, log)
		return out.String(), err
	case a.action == actRepair:
		if a.moveTo != "" {
			if err := moveInstall(a, log); err != nil {
				return out.String(), err
			}
			firstDone()
		}
		if err := repairFirst(ctx, a, log); err != nil {
			return out.String(), err
		}
		firstDone()
	case a.installed:
		if _, err := restoreEnvName(a.envPath()); err != nil {
			return out.String(), err
		}
	}

	if !isLinux() {
		err := runInstallLocal(ctx, a, steps, step, line, log)
		return out.String(), err
	}
	err := runInstallLinux(ctx, a, steps, step, line, log)
	return out.String(), err
}

// runInstallLinux installs on Linux: setup.sh does the binary,
// database, settings and service, then the installer starts the
// service so the site answers when it says it is ready.
func runInstallLinux(ctx context.Context, a *answers, steps []installStep, step func(int), line, log func(string)) error {
	done := 0 // steps done so far
	// The download path already fetched the binary before the
	// prompts, so its first step is done when the install starts.
	if a.source == sourceDownload {
		done = 1
		step(done)
	}

	script, cleanup, env, err := prepareSetupRun(ctx, a)
	if err != nil {
		return fmt.Errorf("could not get the installer ready: %v", err)
	}
	defer cleanup()

	args := []string{}
	if a.source == sourceBuild {
		args = []string{"--build"}
	}
	a.forgetGivenDatabase()
	err = runSetupScript(ctx, script, args, env, steps, done, step, func(l string) {
		if l == databaseCreatedLine {
			a.madeDatabase = true
		}
		line(l)
	})
	// Also after a failure: the database can be there by then.
	if recErr := a.writeRecord(); recErr != nil {
		log("The install could not be remembered: " + recErr.Error())
	}
	if err != nil {
		return err
	}
	// setup.sh's markers cover steps 0-4; the service step is
	// the last one it reports.
	done = 5
	step(done)

	// Every answer and review edit goes into .env here, before the
	// app first reads it.
	envPath := filepath.Join(a.installDir, ".env")
	if err := updateEnvFile(envPath, a.finalEdits()); err != nil {
		return fmt.Errorf("could not write your settings to %s: %v", envPath, err)
	}
	if data, err := os.ReadFile(envPath); err == nil {
		if a.dbLocal && parseEnv(string(data))["DATABASE_URL"] == templateDatabaseURL {
			return fmt.Errorf("the local database was not set up, so %s still has the template's DATABASE_URL", envPath)
		}
	}

	// Start the app, so the site answers when the installer
	// says it is ready. A service that will not start is a
	// warning on the done screen, not a failed install: the
	// files are in place and the operator can see why from the
	// journal. Without systemd there is nothing to start: the
	// operator starts the service by hand.
	if hasSystemd() {
		// setup.sh enables the service.
		if !a.autostart {
			if out, err := runCmd("systemctl", "disable", "evesynapse"); err != nil {
				log("Warning: EveSynapse still starts with this computer (" + out + ").")
			}
		}
		// A restart also applies a new build and new settings to a
		// service that was already running. One that failed too
		// often has to be forgiven first.
		_, _ = runCmd("systemctl", "reset-failed", "evesynapse")
		if out, err := runCmd("systemctl", "restart", "evesynapse"); err != nil {
			log("Warning: EveSynapse did not start (" + strings.TrimSpace(out) + "). See: journalctl -u evesynapse")
			a.startWarning = "EveSynapse did not start; see: journalctl -u evesynapse"
		} else if err := waitHealthy(ctx, a.siteURL()+"/healthz", healthWait); err != nil {
			log("Warning: " + err.Error())
			a.startWarning = err.Error() + " See: journalctl -u evesynapse"
		}
	} else {
		log("No systemd on this machine; start EveSynapse by hand: evesynapse")
		a.startWarning = "No systemd on this machine; start EveSynapse by hand: evesynapse"
	}
	done = 6
	step(done)
	return nil
}

// startNote says how EveSynapse starts on macOS and Windows.
func (a *answers) startNote() string {
	note := "To start EveSynapse, open: " + a.startScript
	if a.hasLauncher && goos == "windows" {
		note = "To start or open it, choose EveSynapse in the Start menu."
	} else if a.hasLauncher {
		note = "To start or open it, find EveSynapse with Spotlight (Command and Space)."
	}
	if a.autostart {
		return "EveSynapse starts at login. " + note
	}
	return note
}

// healthWait is how long a first start may take to answer.
const healthWait = 2 * time.Minute

// waitHealthy polls the app's health check until it answers ok.
// systemctl returns as soon as the process is launched, so this is
// what proves the app actually came up.
func waitHealthy(ctx context.Context, url string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	last := "it did not answer"
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if resp, err := client.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = strings.TrimSpace(strings.ReplaceAll(string(body), "\n", " "))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("EveSynapse started but is not healthy yet (%s)", last)
		case <-time.After(2 * time.Second):
		}
	}
}

// prepareSetupRun gets the embedded setup.sh ready to run and
// returns the script path, a cleanup function, and the
// environment to run it with. For a build from source the
// script is written into the checkout's deploy/ directory, so
// setup.sh works out the checkout as its parent; for a download
// it runs from a temp directory laid out like a checkout root,
// with the .env.example and service unit fetched from the
// release's provider where they could be.
func prepareSetupRun(ctx context.Context, a *answers) (string, func(), []string, error) {
	// The dependency versions come from versions.go, the one
	// place they live: setup.sh reads them from these
	// variables and falls back to its own defaults when run on
	// its own.
	env := append(os.Environ(), a.envVars()...)
	env = append(env, "EVESYNAPSE_GO_VERSION="+goVersion)
	env = append(env, "EVESYNAPSE_PG_VERSION="+postgresMajorVersion)
	if a.source == sourceBuild {
		deployDir := filepath.Join(a.sourceDir, "deploy")
		script, err := writeEmbeddedSetup(deployDir, ".installer-setup.sh")
		if err != nil {
			return "", nil, nil, err
		}
		return script, func() { os.Remove(script) }, env, nil
	}

	tmpRoot, err := os.MkdirTemp("", "evesynapse-install-*")
	if err != nil {
		return "", nil, nil, err
	}
	cleanup := func() { os.RemoveAll(tmpRoot) }
	var envExample, service []byte
	if a.release != nil {
		tag := "v" + a.release.Version
		if data, err := fetchRawFile(ctx, a.release.Provider, tag, ".env.example"); err == nil {
			envExample = data
		}
		if data, err := fetchRawFile(ctx, a.release.Provider, tag, "deploy/evesynapse.service"); err == nil {
			service = data
		}
	}
	script, err := setupRunDir(tmpRoot, envExample, service)
	if err != nil {
		cleanup()
		return "", nil, nil, err
	}
	if a.downloadedBinary != "" {
		env = append(env, "EVESYNAPSE_BINARY="+a.downloadedBinary)
	}
	return script, cleanup, env, nil
}

// runSetupScript runs bash on script with args and env, calling
// step with the count of steps done as the marker lines appear.
// A step whose marker never appears (a local database that was
// already there, for example) is passed over when a later
// step's marker shows: the scan always moves to the highest
// marker seen so far. It returns an error naming the step the
// script stopped at.
func runSetupScript(ctx context.Context, script string, args, env []string, steps []installStep, startStep int, step func(int), line func(string)) error {
	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Env = env
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	done := startStep
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		l := scanner.Text()
		line(l)
		matched := -1
		for j := done; j < len(steps); j++ {
			for _, mk := range steps[j].markers {
				if mk != "" && strings.Contains(l, mk) {
					matched = j
					break
				}
			}
		}
		if matched >= done {
			done = matched + 1
			step(done)
		}
	}
	if err := cmd.Wait(); err != nil {
		name := "Finishing up"
		if done < len(steps) {
			name = steps[done].name
		}
		return fmt.Errorf("the install stopped at %s: %v", name, err)
	}
	return nil
}

// databaseCreatedLine is what setup.sh prints when it made the
// database, and not when it found one.
const databaseCreatedLine = "Created the database 'evesynapse'."

// forgetGivenDatabase notes that a database the person gave in this
// run is theirs, also when the installer made the one before it.
func (a *answers) forgetGivenDatabase() {
	if a.action == actInstall && !a.dbLocal && a.databaseURL != "" && a.databaseURL != "present" {
		a.madeDatabase = false
	}
}

// runInstallLocal installs on macOS and Windows: the binary
// is fetched for this platform (download) or built here with
// the Go the installer provides (build from source),
// PostgreSQL is provisioned on this machine when the install
// uses a local database, the settings are written beside the
// binary, and the app is started and set to start at login.
func runInstallLocal(ctx context.Context, a *answers, steps []installStep, step func(int), line, log func(string)) error {
	done := 0
	binPath := ""
	if a.installed {
		if err := stopLocalApp(a); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(a.installDir, 0o755); err != nil {
		return fmt.Errorf("could not make the install folder: %v", err)
	}
	if a.source == sourceDownload {
		dst := filepath.Join(a.installDir, exeName())
		if err := copyFile(a.downloadedBinary, dst, 0o755); err != nil {
			return fmt.Errorf("could not save the download: %v", err)
		}
		binPath = dst
		log("Downloaded EveSynapse for " + platformName() + ".")
	} else {
		// Building from source needs make, which the installer
		// does not fetch: on macOS it comes with the Xcode
		// Command Line Tools, on Windows it is not standard.
		// Say so plainly before anything is installed, rather
		// than failing at the build step.
		if !commandAvailable("make") {
			return fmt.Errorf("building from source needs make, which is not on this machine; install it (on macOS, the Xcode Command Line Tools) and run this again, or choose Download instead")
		}
		goBin, err := ensureGo(ctx, log)
		if err != nil {
			return fmt.Errorf("could not get Go for the build: %v", err)
		}
		if err := runLocalBuild(ctx, a, goBin, line); err != nil {
			return err
		}
		binPath = filepath.Join(a.sourceDir, "bin", exeName())
	}
	done++
	step(done)

	// The database: provision one on this machine, or use the
	// connection string the operator gave.
	a.forgetGivenDatabase()
	if a.dbLocal {
		url, err := ensurePostgres(ctx, a, log)
		if err != nil {
			return fmt.Errorf("could not set up PostgreSQL: %v", err)
		}
		a.databaseURL = url
		done++
		step(done)
	} else if a.hasOwnDatabase() {
		// The database is the one here, and an uninstall that kept
		// it took the PostgreSQL it runs on.
		if _, err := fetchPostgres(ctx, a.installDir, log); err != nil {
			return fmt.Errorf("could not set up PostgreSQL: %v", err)
		}
	}
	if err := writeLocalEnv(a, binPath); err != nil {
		return fmt.Errorf("could not write the settings: %v", err)
	}
	done++
	step(done)

	if err := a.writeRecord(); err != nil {
		log("The install folder could not be remembered: " + err.Error())
	}
	if err := startLocalApp(ctx, a, binPath, log); err != nil {
		return fmt.Errorf("could not start EveSynapse: %v", err)
	}
	done++
	step(done)
	return nil
}

// runLocalBuild builds the checkout natively: assets, then the
// server, with goBin's directory first on PATH so the build
// uses the Go the installer provided. It streams the build's
// output through line.
func runLocalBuild(ctx context.Context, a *answers, goBin string, line func(string)) error {
	path := os.Getenv("PATH")
	if dir := filepath.Dir(goBin); dir != "" {
		path = dir + string(os.PathListSeparator) + path
	}
	for _, args := range [][]string{{"make", "assets"}, {"make", "build"}} {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = a.sourceDir
		cmd.Env = append(os.Environ(), "PATH="+path)
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		cmd.Stderr = cmd.Stdout
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("could not start %s: %v", strings.Join(args, " "), err)
		}
		scanner := bufio.NewScanner(pipe)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line(scanner.Text())
		}
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("the build stopped at %s: %v", strings.Join(args, " "), err)
		}
	}
	return nil
}

// writeLocalEnv writes the collected settings into a .env beside
// the binary, generating a token key for a new file.
func writeLocalEnv(a *answers, binPath string) error {
	dir := filepath.Dir(binPath)
	envPath := filepath.Join(dir, ".env")
	edits := a.finalEdits()
	// A database set up on this machine has a new role password,
	// so its connection string replaces any earlier one.
	if a.dbLocal && a.databaseURL != "" && a.databaseURL != "present" {
		edits["DATABASE_URL"] = a.databaseURL
	}
	data, err := os.ReadFile(envPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	current := parseEnv(string(data))
	if _, set := edits["TOKEN_ENCRYPTION_KEY"]; !set && current["TOKEN_ENCRYPTION_KEY"] == "" && current["TOKEN_KEY_PROVIDER"] == "" {
		key, err := generateValue(32)
		if err != nil {
			return err
		}
		edits["TOKEN_ENCRYPTION_KEY"] = key
	}
	return updateEnvFile(envPath, edits)
}

// copyFile copies src to dst with the given mode. The copy gets its
// name only when it is whole, and is a new file: macOS ends a program
// whose file was written over.
func copyFile(src, dst string, perm os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return replaceFile(dst, data, perm)
}

// replaceFile writes a file under another name and gives it its own
// when it is whole.
func replaceFile(dst string, data []byte, perm os.FileMode) error {
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := onceReleased(func() error { return os.Rename(tmp, dst) }); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// onceReleased runs change, which replaces or removes a file. Windows
// holds on to the file of a program that ended for a moment, so there
// it is tried for ten seconds.
func onceReleased(change func() error) error {
	err := change()
	for i := 0; i < 20 && err != nil && goos == "windows"; i++ {
		time.Sleep(500 * time.Millisecond)
		err = change()
	}
	return err
}

// exeName is the binary's file name on this platform.
func exeName() string {
	if goos == "windows" {
		return "evesynapse.exe"
	}
	return "evesynapse"
}
