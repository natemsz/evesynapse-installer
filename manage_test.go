package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeInstall fills a folder with what an install on macOS or
// Windows leaves there, and a file of the person's own.
func fakeInstall(t *testing.T) *answers {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	a := &answers{installDir: t.TempDir(), given: map[string]bool{}, edits: map[string]string{}, installed: true}
	for name, body := range map[string]string{
		exeName():                   "program",
		startScriptName():           "script",
		".env":                      "EVE_CLIENT_ID=abc\n",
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
	if !isLinux() {
		t.Skip("it would remove this account's real login item")
	}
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
	if err := os.WriteFile(env, []byte("EVE_CLIENT_SERCET=abc\nADDR=nowhere\n"), 0o600); err != nil {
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
	before, _ := os.ReadFile(env + ".before-repair")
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

// TestSourceCheckoutIsNoInstall: a developer's own .env must never be
// taken for an install, which an uninstall could delete.
func TestSourceCheckoutIsNoInstall(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "evesynapse"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", ".env"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("EVE_CLIENT_ID=abc\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if holdsInstall(dir) {
		t.Error("a source checkout counts as an install")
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
