package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func testReleaseKey(t *testing.T) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return priv, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func makeSignedBundle(t *testing.T, priv ed25519.PrivateKey, version string, sums map[string]string) []byte {
	t.Helper()
	manifest, err := json.Marshal(struct {
		Version string            `json:"version"`
		SHA256  map[string]string `json:"sha256"`
	}{Version: version, SHA256: sums})
	if err != nil {
		t.Fatal(err)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifest))
	bundle, err := json.Marshal(struct {
		Manifest   []byte   `json:"manifest"`
		Signatures []string `json:"signatures"`
	}{Manifest: manifest, Signatures: []string{sig}})
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestFetchProviderReleaseBundleAndFallback(t *testing.T) {
	priv, pubPEM := testReleaseKey(t)
	otherPriv, _ := testReleaseKey(t)
	oldKeys := embeddedTrustedKeys
	embeddedTrustedKeys = pubPEM
	t.Cleanup(func() { embeddedTrustedKeys = oldKeys })

	amdSum := strings.Repeat("aa", 32)
	bundle := makeSignedBundle(t, priv, "1.0.7.6", map[string]string{"amd64": amdSum, "arm64": strings.Repeat("bb", 32)})
	forgedBundle := makeSignedBundle(t, otherPriv, "1.0.7.6", map[string]string{"amd64": amdSum})
	perManifest := []byte(`{"version":"1.0.1.2","arch":"amd64","sha256":"` + amdSum + `"}`)
	perSig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, perManifest)) + "\n")

	var serveBundle, forgeBundle bool
	mux := http.NewServeMux()
	// GitHub latest download endpoints.
	mux.HandleFunc("/natemsz/evesynapse/releases/latest/download/latest.json", func(w http.ResponseWriter, r *http.Request) {
		if !serveBundle {
			http.NotFound(w, r)
			return
		}
		if forgeBundle {
			w.Write(forgedBundle)
			return
		}
		w.Write(bundle)
	})
	mux.HandleFunc("/natemsz/evesynapse/releases/latest/download/latest-amd64.json", func(w http.ResponseWriter, r *http.Request) {
		w.Write(perManifest)
	})
	mux.HandleFunc("/natemsz/evesynapse/releases/latest/download/latest-amd64.json.sig", func(w http.ResponseWriter, r *http.Request) {
		w.Write(perSig)
	})
	// Forgejo releases endpoint serving only latest.json + binary.
	var srvURL string
	mux.HandleFunc("/api/v1/repos/EveSynapse/evesynapse/releases", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"tag_name":"v1.0.7.6","draft":false,"assets":[{"name":"latest.json","browser_download_url":"` + srvURL + `/dl/latest.json"},{"name":"evesynapse-amd64","browser_download_url":"` + srvURL + `/dl/evesynapse-amd64"}]}]`))
	})
	mux.HandleFunc("/dl/latest.json", func(w http.ResponseWriter, r *http.Request) {
		w.Write(bundle)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	oldGH, oldFJ := githubBaseURL, forgejoBaseURL
	githubBaseURL, forgejoBaseURL = srv.URL, srv.URL
	t.Cleanup(func() { githubBaseURL, forgejoBaseURL = oldGH, oldFJ })

	// Bundle present on GitHub (per-platform manifests absent or unused).
	serveBundle = true
	rel, err := fetchProviderRelease(t.Context(), "github", "amd64")
	if err != nil {
		t.Fatalf("github bundle fetch: %v", err)
	}
	if rel.Version != "1.0.7.6" || rel.Manifest.SHA256 != amdSum || rel.Manifest.Arch != "amd64" {
		t.Fatalf("github bundle got %+v", rel)
	}

	// Forged bundle must be refused rather than treated as a transient error.
	forgeBundle = true
	_, err = fetchProviderRelease(t.Context(), "github", "amd64")
	var refusal *refusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("forged bundle err = %v, want *refusalError", err)
	}
	forgeBundle = false

	// Bundle absent (404) falls back to per-platform manifest + .sig.
	serveBundle = false
	rel, err = fetchProviderRelease(t.Context(), "github", "amd64")
	if err != nil {
		t.Fatalf("github per-platform fallback: %v", err)
	}
	if rel.Version != "1.0.1.2" || rel.Manifest.SHA256 != amdSum {
		t.Fatalf("github fallback got %+v", rel)
	}

	// Forgejo release with only latest.json and binary succeeds.
	rel, err = fetchProviderRelease(t.Context(), "forgejo", "amd64")
	if err != nil {
		t.Fatalf("forgejo bundle fetch: %v", err)
	}
	if rel.Version != "1.0.7.6" || rel.Manifest.SHA256 != amdSum {
		t.Fatalf("forgejo bundle got %+v", rel)
	}
}
