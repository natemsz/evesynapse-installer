package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// installerEnv is a settings file the installer wrote.
const installerEnv = "EVE_CLIENT_ID=abc\nTOKEN_ENCRYPTION_KEY=00ff\n" +
	"DATABASE_URL=postgres://evesynapse:0123456789abcdef01234567@localhost:5432/evesynapse?sslmode=disable\n"

// onStandInMac makes the rest of a test work as if on macOS, with an
// empty home folder and no way to run a program: an uninstall run for
// real would stop services and drop databases.
func onStandInMac(t *testing.T) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "record")
	wasOS, wasCmd, wasPG, wasDir := goos, runCmd, runPG, recordDir
	t.Cleanup(func() { goos, runCmd, runPG, recordDir = wasOS, wasCmd, wasPG, wasDir })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	goos = "darwin"
	recordDir = func() (string, error) { return record, nil }
	runCmd = func(name string, args ...string) (string, error) {
		t.Errorf("the test tried to run %s %q", name, args)
		return "", os.ErrPermission
	}
	runPG = func(_, tool string, args ...string) (string, error) { return runCmd(tool, args...) }
}

// fakeInstall fills a folder with what an install on macOS or
// Windows leaves there, and a file of the person's own.
func fakeInstall(t *testing.T) *answers {
	t.Helper()
	onStandInMac(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	a := &answers{installDir: t.TempDir(), given: map[string]bool{}, edits: map[string]string{}, installed: true}
	for name, body := range map[string]string{
		exeName():                   "program",
		exeName() + oldProgramMark:  "program",
		startScriptName():           "script",
		".env":                      installerEnv,
		"evesynapse.log":            "log",
		"postgres/data/PG_VERSION":  "18\n",
		"postgres/pgsql/share/file": "tool",
		"postgres/postgres.log":     "log",
		"my notes.txt":              "mine",
	} {
		path := filepath.Join(a.installDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.findInstall()
	return a
}

// filesIn lists every file under dir.
func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestUninstallRemovesOnlyItsOwn runs the macOS and Windows
// uninstall. The folder can be the person's Downloads.
func TestUninstallRemovesOnlyItsOwn(t *testing.T) {
	for _, tc := range []struct {
		deleteData bool
		left       []string
	}{
		{false, []string{".env", "my notes.txt", "postgres/data/PG_VERSION"}},
		{true, []string{"my notes.txt"}},
	} {
		a := fakeInstall(t)
		a.action, a.deleteData = actUninstall, tc.deleteData
		steps := 0
		if err := uninstallLocal(a, func() { steps++ }, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if left := filesIn(t, a.installDir); !slices.Equal(left, tc.left) {
			t.Errorf("deleting data %t left %q, want %q", tc.deleteData, left, tc.left)
		}
		if want := len(uninstallSteps(a)); steps != want {
			t.Errorf("deleting data %t reported %d steps, want %d", tc.deleteData, steps, want)
		}
	}
}

// TestRepairFindsRenamedSettings: Notepad's .env.txt is found, gets
// its name back, and the file as it was is kept.
func TestRepairFindsRenamedSettings(t *testing.T) {
	a := fakeInstall(t)
	env := a.envPath()
	if err := os.WriteFile(env, []byte(installerEnv+"EVE_CLIENT_SERCET=abc\nADDR=nowhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(env, env+".txt"); err != nil {
		t.Fatal(err)
	}
	if !holdsInstall(a.installDir) {
		t.Error("the install was not found without its .env")
	}
	var notes []string
	if err := repairEnvFile(env, func(s string) { notes = append(notes, s) }); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	if parseEnv(string(got))["EVE_CLIENT_SECRET"] != "abc" {
		t.Errorf("the settings are %q", got)
	}
	backups := envBackups(env)
	if len(backups) != 1 {
		t.Fatalf("the file as it was is kept %d times", len(backups))
	}
	before, _ := os.ReadFile(backups[0])
	if !strings.Contains(string(before), "SERCET") {
		t.Errorf("the file as it was is %q", before)
	}
	said := strings.Join(notes, "\n")
	for _, want := range []string{".env.txt", "EVE_CLIENT_SERCET", "Check ADDR"} {
		if !strings.Contains(said, want) {
			t.Errorf("the notes don't mention %s:\n%s", want, said)
		}
	}
	if strings.Contains(said, "abc") {
		t.Errorf("the notes show a secret:\n%s", said)
	}
}

// TestOtherProjectsAreNoInstall: the installer runs in any folder. One
// taken for an install by mistake could have its files deleted.
func TestOtherProjectsAreNoInstall(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a web project":     {".env": "DATABASE_URL=postgres://a@localhost/a\nADDR=:80\n", "postgres/data/PG_VERSION": "18\n"},
		"another EVE tool":  {".env": "EVE_CLIENT_ID=abc\nTOKEN_ENCRYPTION_KEY=00ff\n"},
		"a renamed .env":    {".env.txt": "DISCORD_BOT_TOKEN=abc\n"},
		"a source checkout": {".env": installerEnv, "go.mod": "module evesynapse\n", "cmd/evesynapse/main.go": "package main\n", exeName(): "program"},
	} {
		dir := t.TempDir()
		for file, body := range files {
			path := filepath.Join(dir, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if holdsInstall(dir) {
			t.Errorf("%s counts as an install", name)
		}
	}
}

// TestUninstallLeavesOthersDatabaseFolder: without a sign that the
// installer made it, a postgres folder beside the app stays.
func TestUninstallLeavesOthersDatabaseFolder(t *testing.T) {
	a := fakeInstall(t)
	a.action, a.deleteData = actUninstall, true
	if err := os.RemoveAll(filepath.Join(a.installDir, "postgres", "pgsql")); err != nil {
		t.Fatal(err)
	}
	env := "TOKEN_ENCRYPTION_KEY=00ff\nEVE_CLIENT_ID=abc\nDATABASE_URL=postgres://me:mine@db.example.com/eve\n"
	if err := os.WriteFile(a.envPath(), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	a.findInstall()
	if err := uninstallLocal(a, func() {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	want := []string{"my notes.txt", "postgres/data/PG_VERSION", "postgres/postgres.log"}
	if left := filesIn(t, a.installDir); !slices.Equal(left, want) {
		t.Errorf("it left %q, want %q", left, want)
	}
}

// TestUninstallAsksNoOtherServer: with the installer's own data folder
// gone, a PostgreSQL that answers is somebody else's. The stand-in
// fails the test when a tool is run.
func TestUninstallAsksNoOtherServer(t *testing.T) {
	a := fakeInstall(t)
	a.action, a.deleteData = actUninstall, true
	if err := os.RemoveAll(filepath.Join(a.installDir, "postgres", "data")); err != nil {
		t.Fatal(err)
	}
	if err := uninstallLocal(a, func() {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if left := filesIn(t, a.installDir); !slices.Equal(left, []string{"my notes.txt"}) {
		t.Errorf("it left %q", left)
	}
}

// TestUninstallDeletesRenamedSettings: they hold secrets too.
func TestUninstallDeletesRenamedSettings(t *testing.T) {
	a := fakeInstall(t)
	a.action, a.deleteData = actUninstall, true
	if err := os.Rename(a.envPath(), a.envPath()+".txt"); err != nil {
		t.Fatal(err)
	}
	if err := uninstallLocal(a, func() {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if left := filesIn(t, a.installDir); !slices.Equal(left, []string{"my notes.txt"}) {
		t.Errorf("it left %q", left)
	}
}

// TestMadeThisDatabase: somebody's own database can have our name.
// What the installer remembers counts, and a guess only without it.
func TestMadeThisDatabase(t *testing.T) {
	made := "postgres://evesynapse:0123456789abcdef01234567@localhost:5432/evesynapse"
	own := "postgres://evesynapse:hunter2@localhost:5432/evesynapse"
	yes, no := &installRecord{Database: true}, &installRecord{}
	for _, tc := range []struct {
		conn string
		rec  *installRecord
		want bool
	}{
		{made, nil, true},
		{own, nil, false},
		{made, no, false},
		{own, yes, true},
		{"postgres://localhost:5432/evesynapse", yes, false},
		{"postgres://evesynapse:0123456789abcdef01234567@db.example.com/evesynapse", yes, false},
	} {
		a := fakeInstall(t)
		if err := os.WriteFile(a.envPath(), []byte("TOKEN_ENCRYPTION_KEY=00ff\nEVE_CLIENT_ID=abc\nDATABASE_URL="+tc.conn+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.rec != nil {
			a.madePostgres, a.madeDatabase = tc.rec.Postgres, tc.rec.Database
			if err := a.writeRecord(); err != nil {
				t.Fatal(err)
			}
		}
		a.findInstall()
		if got := a.madeThisDatabase(a.connection()); got != tc.want {
			t.Errorf("with the record %+v, %s counts as ours: %t", tc.rec, tc.conn, got)
		}
	}
}

// TestClaimPostgres: a postgres folder that was there first stays its
// owner's, and a new one is remembered before the install is done.
func TestClaimPostgres(t *testing.T) {
	for _, there := range []bool{false, true} {
		onStandInMac(t)
		a := &answers{installDir: t.TempDir()}
		if there {
			if err := os.MkdirAll(filepath.Join(postgresHome(a.installDir), "data"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		a.claimPostgres()
		rec, _ := readRecord()
		if a.madePostgres == there || rec.Postgres == there {
			t.Errorf("folder there first %t: claimed %t, remembered %t", there, a.madePostgres, rec.Postgres)
		}
	}
}

// TestWindowsInstallFolder: a new install goes to the account's programs
// folder and nothing goes where the installer was downloaded to. An
// install that is somewhere else already stays there.
func TestWindowsInstallFolder(t *testing.T) {
	put := func(t *testing.T, dir string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, startScriptName()), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	setUp := func(t *testing.T) (downloads, programs string) {
		onStandInMac(t)
		goos = "windows"
		runCmd = func(string, ...string) (string, error) { return "", os.ErrNotExist }
		local := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", local)
		t.Setenv("LOCALAPPDATA", local)
		downloads = t.TempDir()
		t.Chdir(downloads)
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		return downloads, filepath.Join(cache, "Programs", "EveSynapse")
	}
	// The same folder can have two names, as /tmp has on macOS.
	same := func(a, b string) bool {
		x, _ := filepath.EvalSymlinks(a)
		y, _ := filepath.EvalSymlinks(b)
		return a == b || x != "" && x == y
	}

	t.Run("new", func(t *testing.T) {
		_, programs := setUp(t)
		a := &answers{}
		a.detectExisting()
		if a.installed || a.installDir != programs {
			t.Errorf("a new install goes to %s, want %s", a.installDir, programs)
		}
	})
	t.Run("one in the downloads folder", func(t *testing.T) {
		downloads, _ := setUp(t)
		put(t, downloads)
		a := &answers{}
		a.detectExisting()
		if !a.installed || !same(a.installDir, downloads) {
			t.Errorf("found %t in %s, want the one in %s", a.installed, a.installDir, downloads)
		}
	})
	t.Run("one it remembers", func(t *testing.T) {
		setUp(t)
		earlier := &answers{installDir: put(t, t.TempDir())}
		if err := earlier.writeRecord(); err != nil {
			t.Fatal(err)
		}
		a := &answers{}
		a.detectExisting()
		if !a.installed || a.installDir != earlier.installDir {
			t.Errorf("found %t in %s, want the one in %s", a.installed, a.installDir, earlier.installDir)
		}
		if err := a.setInstallDir(t.TempDir()); err == nil {
			t.Error("an install that is there moved to another folder")
		}
	})
}

// TestSetInstallDir: a folder that holds something else, or can't be
// written to, is refused before anything is installed.
func TestSetInstallDir(t *testing.T) {
	onStandInMac(t)
	free, theirs, ours := t.TempDir(), t.TempDir(), t.TempDir()
	file := filepath.Join(theirs, ".env")
	if err := os.WriteFile(file, []byte("DISCORD_BOT_TOKEN=abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ours, startScriptName()), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir string
		ok  bool
	}{
		{free, true},
		{filepath.Join(free, "Games & tools", "EveSynapse"), true},
		{theirs, false},
		{ours, false},
		{filepath.Join(file, "EveSynapse"), false},
		{"EveSynapse", false},
		{"", false},
	} {
		a := &answers{installDir: "/before"}
		err := a.setInstallDir(tc.dir)
		want := "/before"
		if tc.ok {
			want = tc.dir
		}
		if (err == nil) != tc.ok || a.installDir != want {
			t.Errorf("%q: the folder is %s, error %v", tc.dir, a.installDir, err)
		}
	}
	if left := filesIn(t, free); len(left) != 0 {
		t.Errorf("checking the folder left %q in it", left)
	}
}

// TestMoveInstall: a move takes all of the install along and nothing
// else, on the same disk and to another one, and is remembered.
func TestMoveInstall(t *testing.T) {
	a := fakeInstall(t)
	allowChmod(t)
	before := filesIn(t, a.installDir)
	old, to := a.installDir, filepath.Join(t.TempDir(), "Programs", "EveSynapse")
	if err := a.setMoveTo(to); err != nil {
		t.Fatal(err)
	}
	if err := moveInstall(a, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if left := filesIn(t, old); !slices.Equal(left, []string{"my notes.txt"}) {
		t.Errorf("the old folder still has %q", left)
	}
	want := slices.DeleteFunc(before, func(f string) bool { return f == "my notes.txt" })
	if got := filesIn(t, to); !slices.Equal(got, want) {
		t.Errorf("the new folder has %q, want %q", got, want)
	}
	next := &answers{installDir: old}
	next.findInstall()
	if !next.installed || next.installDir != to || !next.madePostgres {
		t.Errorf("the next run finds %t in %s, made its database %t", next.installed, next.installDir, next.madePostgres)
	}
}

// TestMoveKeepsAllOrNothing: files that can't go along bring the others
// back, and a copy that fails takes nothing away.
func TestMoveKeepsAllOrNothing(t *testing.T) {
	for name, move := range map[string]func([]string, string) error{"by name": moveByName, "by copy": moveByCopy} {
		t.Run(name, func(t *testing.T) {
			a := fakeInstall(t)
			allowChmod(t)
			before, to := filesIn(t, a.installDir), t.TempDir()
			items := []string{a.envPath(), postgresHome(a.installDir)}
			gone := filepath.Join(a.installDir, "gone")
			if err := move(append(items, gone), to); err == nil {
				t.Fatal("it moved a file that is not there")
			}
			if after := filesIn(t, a.installDir); !slices.Equal(after, before) {
				t.Errorf("the old folder has %q, want %q", after, before)
			}
			if made := filesIn(t, to); len(made) != 0 {
				t.Errorf("the new folder has %q", made)
			}
			if err := move(items, to); err != nil {
				t.Fatal(err)
			}
			if got := filesIn(t, to); len(got) != 4 || isFile(a.envPath()) {
				t.Errorf("it moved %q", got)
			}
		})
	}
}

// allowChmod lets a test on the stand-in Mac set permissions, which the
// stand-in has no need to do.
func allowChmod(t *testing.T) {
	refuse := runCmd
	runCmd = func(name string, args ...string) (string, error) {
		if name == "chmod" {
			return "", nil
		}
		return refuse(name, args...)
	}
}

// TestMoveIsOffered: the first question can move an install, asks where
// to, and goes back without having changed anything.
func TestMoveIsOffered(t *testing.T) {
	a := fakeInstall(t)
	was := a.installDir
	var m tea.Model = newModel(a, true)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	m, _ = m.Update(startMsg{})
	for range moveChoice {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := m.(model)
	if got.stage != stageMoveTo || got.input.Value() != newInstallDir() {
		t.Fatalf("Move leads to stage %d, offering %q", got.stage, got.input.Value())
	}
	got.input.SetValue(was)
	m, _ = got.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := m.(model); got.stage != stageMoveTo || a.moveTo != "" {
		t.Errorf("moving it to where it is leads to stage %d", got.stage)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.(model); got.stage != stageManage || a.moveTo != "" || a.action != actInstall {
		t.Errorf("going back leads to stage %d, action %d, folder %q", got.stage, a.action, a.moveTo)
	}
}

// TestDeletingDataTakesTwoAnswers: the menu starts on updating, and
// deleting the data asks again, starting on going back.
func TestDeletingDataTakesTwoAnswers(t *testing.T) {
	press := func(m tea.Model, keys ...tea.KeyType) tea.Model {
		for _, k := range keys {
			m, _ = m.Update(tea.KeyMsg{Type: k})
		}
		return m
	}
	a := &answers{installed: true, installDir: "/somewhere", given: map[string]bool{}}
	var m tea.Model = newModel(a, true)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	m, _ = m.Update(startMsg{})
	if got := m.(model); got.stage != stageManage || got.choice != int(actInstall) {
		t.Fatalf("the run starts at stage %d on answer %d", got.stage, got.choice)
	}
	m = press(m, tea.KeyDown, tea.KeyDown, tea.KeyEnter, tea.KeyDown, tea.KeyEnter)
	if got := m.(model); got.stage != stageDeleteData || !strings.Contains(stripANSI(got.View()), deleteWarning) {
		t.Fatalf("choosing to delete the data went to stage %d", got.stage)
	}
	m = press(m, tea.KeyEnter)
	if got := m.(model); got.stage != stageUninstall || got.quitting {
		t.Errorf("the first answer went to stage %d, want back", got.stage)
	}
	if a.deleteData {
		t.Error("going back still deletes the data")
	}
}
