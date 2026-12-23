package main

import (
	"strings"
	"testing"
)

func TestRepairEnv(t *testing.T) {
	for name, tc := range map[string]struct {
		in, want string
		fixes    int
	}{
		"nothing wrong":       {"# note: keep\nADDR=127.0.0.1:8080\nMY_OWN=1\n", "# note: keep\nADDR=127.0.0.1:8080\nMY_OWN=1\n", 0},
		"misspelled":          {"EVE_CLIENT_SERCET=abc\n", "EVE_CLIENT_SECRET=abc\n", 1},
		"small letters":       {"eve-client-id=abc\n", "EVE_CLIENT_ID=abc\n", 1},
		"real one is set":     {"EVE_CLIENT_ID=abc\nEVE_CLIENT_IDS=old\n", "EVE_CLIENT_ID=abc\nEVE_CLIENT_IDS=old\n", 0},
		"another app key":     {"RANVIA_URL=https://example.com\n", "RANVIA_URL=https://example.com\n", 0},
		"colon":               {"EVE_CLIENT_ID: abc\n", "EVE_CLIENT_ID=abc\n", 1},
		"spaces":              {"EVE_CLIENT_ID = abc\n", "EVE_CLIENT_ID = abc\n", 0},
		"curly quotes":        {"EVE_CLIENT_ID=\u201cabc\u201d\n", "EVE_CLIENT_ID=\"abc\"\n", 1},
		"byte order mark":     {"\ufeffADDR=127.0.0.1:8080\r\n", "ADDR=127.0.0.1:8080\r\n", 1},
		"UTF-16":              {"\xff\xfeA\x00D\x00D\x00R\x00=\x001\x00", "ADDR=1", 1},
		"address stays whole": {"DATABASE_URL=postgres://a:b@localhost:5432/c?x=1\n", "DATABASE_URL=postgres://a:b@localhost:5432/c?x=1\n", 0},
	} {
		got, fixed := repairEnv(tc.in)
		if got != tc.want || len(fixed) != tc.fixes {
			t.Errorf("%s: got %q with %d fixes %q, want %q with %d", name, got, len(fixed), fixed, tc.want, tc.fixes)
		}
		if strings.Contains(strings.Join(fixed, " "), "abc") {
			t.Errorf("%s: a fix names a value: %q", name, fixed)
		}
	}
}
