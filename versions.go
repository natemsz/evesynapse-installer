// Dependency versions, the one place they live.
//
// The Go version and the PostgreSQL version the installer
// provisions are defined here and read from here everywhere:
// the Linux setup.sh gets them as environment variables when
// the installer runs it, and the macOS and Windows provisioning
// builds its download addresses from them. Updating a
// dependency later is a one-line change in this file.
//
//	Go: the version the EveSynapse tree needs (its go.mod
//	names it). The installer fetches the official Go release
//	for the platform when the machine's Go is missing or older;
//	a distro's Go package is never trusted to be new enough.
//	PostgreSQL: the major version the installer provisions.
//	On Linux it is the package the distro installs; on macOS
//	and Windows it is the EnterpriseDB binaries release below.
package main

import (
	"fmt"
	"runtime"
)

// goVersion is the Go the EveSynapse tree needs.
const goVersion = "1.27.4"

// postgresMajorVersion is the PostgreSQL major version the
// installer provisions.
const postgresMajorVersion = "16"

// postgresEDBVersion is the EnterpriseDB binaries release the
// macOS and Windows installs fetch: the full release in the
// download file's name (postgresql-16.10-1-osx-binaries.zip).
// EnterpriseDB publishes one binaries zip per platform; the
// macOS zip is a universal build (Intel and Apple Silicon),
// and the Windows zip is an x64 build, which runs under
// emulation on Windows on ARM.
const postgresEDBVersion = "16.10-1"

// goDownloadURL is the official Go release for a platform:
// the tarball on Linux and macOS, the zip on Windows.
func goDownloadURL(goos, goarch string) string {
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("https://go.dev/dl/go%s.%s-%s.%s", goVersion, goos, goarch, ext)
}

// postgresEDBURL is the EnterpriseDB PostgreSQL binaries zip
// for a platform. Both macOS CPU kinds take the one macOS zip,
// both Windows CPU kinds take the one x64 zip.
func postgresEDBURL(goos, goarch string) (string, error) {
	switch goos {
	case "darwin":
		return fmt.Sprintf("https://get.enterprisedb.com/postgresql/postgresql-%s-osx-binaries.zip", postgresEDBVersion), nil
	case "windows":
		return fmt.Sprintf("https://get.enterprisedb.com/postgresql/postgresql-%s-windows-x64-binaries.zip", postgresEDBVersion), nil
	}
	return "", fmt.Errorf("no EnterpriseDB PostgreSQL binaries for %s/%s", goos, goarch)
}

// goDownloadURLForThisMachine is the official Go release for
// the machine the installer is running on.
func goDownloadURLForThisMachine() string {
	return goDownloadURL(runtime.GOOS, runtime.GOARCH)
}

// postgresEDBURLForThisMachine is the EnterpriseDB PostgreSQL
// binaries zip for the machine the installer is running on.
func postgresEDBURLForThisMachine() (string, error) {
	return postgresEDBURL(runtime.GOOS, runtime.GOARCH)
}
