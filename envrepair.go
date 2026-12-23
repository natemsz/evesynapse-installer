// Repairing a settings file somebody edited by hand: the wrong file
// name, the wrong encoding, a misspelled setting.
package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// misnamedEnvFiles are names .env ends up with by accident. Notepad
// adds .txt, and Windows hides it.
var misnamedEnvFiles = []string{".env.txt", "env.txt", "env", ".env.env"}

// findMisnamedEnv returns the settings file in dir that has one of
// those names, or "". It has to hold an EveSynapse setting.
func findMisnamedEnv(dir string) string {
	for _, name := range misnamedEnvFiles {
		path := filepath.Join(dir, name)
		if hasSettings(path) {
			return path
		}
	}
	return ""
}

// hasSettings reports whether a file sets at least one setting the
// installer knows.
func hasSettings(path string) bool {
	if !isFile(path) {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	text, _ := repairEnv(string(data))
	for key := range parseEnv(text) {
		if _, ok := settingFor(key); ok {
			return true
		}
	}
	return false
}

// isFile reports whether path is a regular file.
func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// settingLine takes a line apart that sets something, also when it
// has a colon or only a space where the equals sign belongs.
var settingLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z][A-Za-z0-9_-]*)(\s*[=:]\s*|\s+)(.*)$`)

// smartQuotes turns the quotes a word processor makes into plain
// ones.
var smartQuotes = strings.NewReplacer("\u201c", `"`, "\u201d", `"`, "\u2018", "'", "\u2019", "'")

// repairEnv puts right what stops the app or systemd from reading a
// settings file, and says what it changed. Comments, and settings the
// installer doesn't know, stay as they are.
func repairEnv(data string) (string, []string) {
	var fixed []string
	text, reencoded := decodeText(data)
	if reencoded {
		fixed = append(fixed, "The settings file was saved in an encoding EveSynapse can't read.")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")

	lines := strings.Split(text, "\n")
	set := parseEnv(text)
	for i, l := range lines {
		m := settingLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		typed, sep, value := m[1], strings.TrimSpace(m[2]), strings.TrimSpace(m[3])
		key := knownKey(typed, set)
		if key == "" {
			continue
		}
		// Without an equals sign it could be a sentence. A setting
		// is spelled right, has one word after it and isn't set.
		if sep != "=" && (key != typed || set[key] != "" || value == "" || strings.ContainsAny(value, " \t")) {
			continue
		}
		if plain := smartQuotes.Replace(value); plain != value {
			value = plain
			fixed = append(fixed, key+" had curly quotes around its value.")
		}
		if key != typed {
			fixed = append(fixed, typed+" was meant to be "+key+".")
			set[key] = value
		}
		if sep != "=" {
			fixed = append(fixed, key+" had no equals sign.")
		}
		lines[i] = key + "=" + value
	}
	return strings.Join(lines, "\n"), fixed
}

// knownKey is the setting a typed name stands for, or "". A name one
// or two letters off counts only while the real one isn't set.
func knownKey(typed string, set map[string]string) string {
	if _, ok := settingFor(typed); ok {
		return typed
	}
	tidy := strings.ToUpper(strings.ReplaceAll(typed, "-", "_"))
	if _, ok := settingFor(tidy); ok && set[tidy] == "" {
		return tidy
	}
	if len(tidy) < 8 || slices.Contains(otherAppKeys, tidy) {
		return ""
	}
	found := ""
	for _, s := range settingsCatalog {
		if set[s.Key] != "" || editDistance(tidy, s.Key) > 2 {
			continue
		}
		if found != "" {
			return "" // two settings are as close
		}
		found = s.Key
	}
	return found
}

// otherAppKeys are settings the app reads that the installer doesn't
// list, so none is taken for a misspelled one.
var otherAppKeys = []string{
	"ASSETS_PATH", "EVE_ALLOWED_ENFORCE", "EVE_SDE_API_URL", "EVESYNAPSE_UPDATE_REPO",
	"EVESYNAPSE_WORKER_LANES", "GEMINI_MODEL", "GOMEMLIMIT", "PUBLIC_TOOLS",
	"PUBLIC_TOOLS_DISABLED", "RANVIA_CACHE_DIR", "RANVIA_URL",
}

// decodeText returns the text of a file saved as UTF-16, or with a
// byte order mark, the way Notepad and PowerShell write them.
func decodeText(data string) (text string, changed bool) {
	if rest, ok := strings.CutPrefix(data, "\ufeff"); ok {
		return rest, true
	}
	var order binary.ByteOrder
	switch {
	case strings.HasPrefix(data, "\xff\xfe"):
		order = binary.LittleEndian
	case strings.HasPrefix(data, "\xfe\xff"):
		order = binary.BigEndian
	default:
		return data, false
	}
	raw := []byte(data[2:])
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, order.Uint16(raw[i:]))
	}
	return string(utf16.Decode(units)), true
}

// editDistance counts the letters to add, drop, change or swap with
// the next one to get from a to b.
func editDistance(a, b string) int {
	if utf8.RuneCountInString(a)-utf8.RuneCountInString(b) > 2 {
		return 3
	}
	rows := make([][]int, len(a)+1)
	for i := range rows {
		rows[i] = make([]int, len(b)+1)
		rows[i][0] = i
	}
	for j := range rows[0] {
		rows[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			rows[i][j] = min(rows[i-1][j]+1, rows[i][j-1]+1, rows[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				rows[i][j] = min(rows[i][j], rows[i-2][j-2]+1)
			}
		}
	}
	return rows[len(a)][len(b)]
}
