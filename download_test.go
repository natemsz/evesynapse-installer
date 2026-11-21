package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMirrorBinaryURL(t *testing.T) {
	// Linux carries the bare arch, so the mirror's versioned
	// binary is the installer's own binary name.
	if got := mirrorBinaryURL("1.0.0.8", "amd64"); got != "https://cdn.synap6.io/evesynapse/v1.0.0.8/evesynapse-amd64" {
		t.Errorf("mirrorBinaryURL amd64 = %q", got)
	}
	if got := mirrorBinaryURL("1.0.0.8", "arm64"); got != "https://cdn.synap6.io/evesynapse/v1.0.0.8/evesynapse-arm64" {
		t.Errorf("mirrorBinaryURL arm64 = %q", got)
	}
	// The mirror carries only the Linux server binary, so
	// other platforms get no mirror address.
	if got := mirrorBinaryURL("1.0.0.8", "windows-amd64"); got != "" {
		t.Errorf("mirrorBinaryURL windows-amd64 = %q, want empty", got)
	}
	if got := mirrorBinaryURL("1.0.0.8", "darwin-arm64"); got != "" {
		t.Errorf("mirrorBinaryURL darwin-arm64 = %q, want empty", got)
	}
}

// fakeLinuxBinary is a byte string big enough to pass the
// download's size check and headed by a Linux amd64 ELF header,
// so the executable check passes. It is not a runnable program.
func fakeLinuxBinary(t *testing.T) []byte {
	t.Helper()
	fake := make([]byte, downloadMinBytes+1024)
	fake[0], fake[1], fake[2], fake[3] = 0x7f, 'E', 'L', 'F'
	binary.LittleEndian.PutUint16(fake[18:20], elfMachineAMD64)
	return fake
}

func TestDownloadBinaryMirrorFallback(t *testing.T) {
	fake := fakeLinuxBinary(t)
	sum := sha256.Sum256(fake)
	rel := &releaseInfo{
		Version:   "1.0.0.8",
		Manifest:  releaseManifest{Version: "1.0.0.8", Arch: "amd64", SHA256: hex.EncodeToString(sum[:])},
		BinaryURL: "",
	}
	mirrorHits := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/forge/evesynapse-amd64", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/evesynapse/v1.0.0.8/evesynapse-amd64", func(w http.ResponseWriter, r *http.Request) {
		mirrorHits++
		w.Write(fake)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldMirror := releaseMirrorBaseURL
	releaseMirrorBaseURL = srv.URL
	t.Cleanup(func() { releaseMirrorBaseURL = oldMirror })
	rel.BinaryURL = srv.URL + "/forge/evesynapse-amd64"

	dest := filepath.Join(t.TempDir(), "evesynapse-amd64")
	if err := downloadBinary(t.Context(), rel, dest, nil); err != nil {
		t.Fatalf("downloadBinary with the forge failing = %v", err)
	}
	if mirrorHits != 1 {
		t.Errorf("mirror hits = %d, want 1", mirrorHits)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("reading the downloaded binary: %v", err)
	}
	if len(got) != len(fake) {
		t.Errorf("downloaded %d bytes, want %d", len(got), len(fake))
	}
}

func TestDownloadBinaryPrefersForge(t *testing.T) {
	fake := fakeLinuxBinary(t)
	sum := sha256.Sum256(fake)
	rel := &releaseInfo{
		Version:  "1.0.0.8",
		Manifest: releaseManifest{Version: "1.0.0.8", Arch: "amd64", SHA256: hex.EncodeToString(sum[:])},
	}
	mirrorHits := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/forge/evesynapse-amd64", func(w http.ResponseWriter, r *http.Request) {
		w.Write(fake)
	})
	mux.HandleFunc("/evesynapse/v1.0.0.8/evesynapse-amd64", func(w http.ResponseWriter, r *http.Request) {
		mirrorHits++
		w.Write(fake)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldMirror := releaseMirrorBaseURL
	releaseMirrorBaseURL = srv.URL
	t.Cleanup(func() { releaseMirrorBaseURL = oldMirror })
	rel.BinaryURL = srv.URL + "/forge/evesynapse-amd64"

	dest := filepath.Join(t.TempDir(), "evesynapse-amd64")
	if err := downloadBinary(t.Context(), rel, dest, nil); err != nil {
		t.Fatalf("downloadBinary = %v", err)
	}
	if mirrorHits != 0 {
		t.Errorf("mirror hits = %d, want 0: the forge's binary is used when it works", mirrorHits)
	}
}
