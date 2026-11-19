// Tests for the files the installer embeds and distributes
// as one binary.
//
// setup.sh and trusted_keys.pem are copies of files from the
// evesynapse repo (deploy/setup.sh and
// internal/releasesig/trusted_keys.pem). They are synced by
// copying them in when they change there; see the README.
// These tests check what this repo can check on its own: the
// embedded copies match the files beside them, the embedded
// setup.sh is a valid shell script that carries the dependency
// versions, and the embedded keys parse.
package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestEmbeddedSetupMatchesFile(t *testing.T) {
	want, err := os.ReadFile("setup.sh")
	if err != nil {
		t.Fatalf("read setup.sh: %v", err)
	}
	if !bytes.Equal(embeddedSetup, want) {
		t.Errorf("embedded setup.sh does not match setup.sh in this repo")
	}
}

func TestEmbeddedSetupIsValid(t *testing.T) {
	if len(embeddedSetup) == 0 {
		t.Fatal("embedded setup.sh is empty")
	}
	// Write it out and let bash check its syntax.
	f, err := os.CreateTemp("", "installer-setup-*.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(embeddedSetup); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if out, err := exec.Command("bash", "-n", f.Name()).CombinedOutput(); err != nil {
		t.Fatalf("embedded setup.sh does not parse: %v (%s)", err, out)
	}
	for _, want := range []string{
		`GO_VERSION="${EVESYNAPSE_GO_VERSION:-`,
		`PG_VERSION="${EVESYNAPSE_PG_VERSION:-`,
		"install_postgres",
		"fetch_go",
		"apt-get",
		"zypper",
	} {
		if !strings.Contains(string(embeddedSetup), want) {
			t.Errorf("embedded setup.sh does not contain %q", want)
		}
	}
}

func TestEmbeddedTrustedKeysMatchFile(t *testing.T) {
	want, err := os.ReadFile("trusted_keys.pem")
	if err != nil {
		t.Fatalf("read trusted_keys.pem: %v", err)
	}
	if !bytes.Equal(embeddedTrustedKeys, want) {
		t.Errorf("embedded trusted_keys.pem does not match trusted_keys.pem in this repo")
	}
}

func TestEmbeddedTrustedKeysParse(t *testing.T) {
	if len(embeddedTrustedKeys) == 0 {
		t.Fatal("embedded trusted_keys.pem is empty")
	}
	keys, err := readTrustedKeys()
	if err != nil {
		t.Fatalf("embedded trusted_keys.pem does not parse: %v", err)
	}
	if len(keys) == 0 {
		t.Fatal("embedded trusted_keys.pem holds no keys")
	}
}
