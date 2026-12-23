# EveSynapse installer

The interactive installer for [EveSynapse](https://evesynapse.app).
Download the installer for your platform and run it; it asks for
the settings the app needs, shows a review screen where every
value can be changed, and then installs it.

## Getting it

Download the installer for your platform from the
[releases](https://forge.natems.dev/EveSynapse/evesynapse-installer/releases)
(or [GitHub](https://github.com/natemsz/evesynapse-installer/releases)):

- `evesynapse-installer-linux-amd64`, `evesynapse-installer-linux-arm64`
- `evesynapse-installer-darwin-amd64`, `evesynapse-installer-darwin-arm64`
- `evesynapse-installer-windows-amd64.exe`, `evesynapse-installer-windows-arm64.exe`

Then run it:

```
# Linux
sudo ./evesynapse-installer-linux-amd64

# macOS / Windows
./evesynapse-installer-darwin-arm64
.\evesynapse-installer-windows-amd64.exe
```

It also runs with `--dry-run` (prompts and review, then stops
before installing) and `--source=build|download`. Every prompt
is settable by environment variable (`EVESYNAPSE_SOURCE`,
`EVESYNAPSE_SOURCE_DIR`, `EVESYNAPSE_DATABASE_URL`,
`EVESYNAPSE_EVE_CLIENT_ID`, `EVESYNAPSE_EVE_CLIENT_SECRET`,
`EVESYNAPSE_ESI_CONTACT`, `EVESYNAPSE_AUTOSTART=on|off`,
`EVESYNAPSE_INSTALL_DIR` on macOS and Windows), so a
scripted install works with no prompts. When stdout is not a terminal, the prompts are
plain questions on stdin/stdout instead of the full-screen
interface.

## What it does

On every platform the installer is offered for, it provides
PostgreSQL and Go itself. Either it goes full hog or it does
not offer that platform at all; there is no half state where
it fails partway and leaves you to finish it by hand.

- **Linux** (amd64, arm64): installs the app into
  `/opt/evesynapse`, provisions PostgreSQL from the package
  manager (apt on Debian/Ubuntu, dnf on RHEL family, pacman
  on Arch, zypper on openSUSE), creates the role and database,
  writes `.env`, installs the systemd service and starts it.
  Building from source fetches the official Go release when
  the machine's Go is missing or too old.
- **macOS** (amd64, arm64): downloads the matching app binary,
  fetches Go and the EnterpriseDB PostgreSQL binaries, starts
  a local PostgreSQL under the install directory, writes
  `.env`, starts the app and sets it to start at login
  (launchd). It installs into
  `~/Library/Application Support/EveSynapse`. EveSynapse in the
  Applications folder of your account starts it and opens it in the
  browser; Spotlight finds it.
- **Windows** (amd64, arm64): the same, with the app set to
  start at login (the account's startup apps). It installs into
  `%LOCALAPPDATA%\Programs\EveSynapse`, the folder for programs
  one account installs, and needs no admin rights. EveSynapse in
  the Start menu starts it and opens it in the browser.

On macOS and Windows the review screen can change the folder of a new
install. Installer 1.1.0 and earlier installed into the folder they
were run in, often Downloads. An update leaves EveSynapse where it is;
see below to move it.

Starting by itself is a question in the install, on by default.
On macOS and Windows the installer writes a start script,
`start-evesynapse.command` or `start-evesynapse.cmd`, that starts the
PostgreSQL it set up and then the app. The login item runs that
script; with the option off, run it yourself.

## Repairing and uninstalling

Run the installer again. When it finds EveSynapse it asks whether
to update, repair, uninstall or move it. On macOS and Windows it
remembers the install folder, so it can be run from anywhere.

A repair (`--repair`) keeps your settings and data. It puts back:

- the program, the start script, the service or login item, the
  Start menu entry or the macOS app, and the PostgreSQL files the
  installer downloaded
- a settings file renamed to `.env.txt` or saved in the wrong
  encoding, and settings with a misspelled name. The file as it
  was is kept beside it, named `.env.before-repair-` and the time
- file permissions
- the app's sign-in to the database the installer made

It lists what it changed, and the settings it can't fix itself.

A move (`--move`, on macOS and Windows) takes the program, your
settings and your database to the usual folder, or to
`EVESYNAPSE_INSTALL_DIR`. Other files in the old folder stay there. It
ends with a repair, which also updates the program.

An uninstall (`--uninstall`) keeps your settings and database for
a later install. `--uninstall --delete-data` deletes them too.
Only files the installer or the app made are removed, and only a
database the installer made. On Linux PostgreSQL itself stays
installed.

The app listens on 127.0.0.1:8080. Your reverse proxy is yours
to arrange: point Ferron, Caddy, nginx, or a Cloudflare Tunnel
at 127.0.0.1:8080 to reach it from the internet.

## Dependency versions

The versions the installer provisions live in one place,
`versions.go`, and every fetch, check and message reads from
there. Updating a dependency later is a one-line change in
that file.

| Dependency | Version | Where it comes from |
| --- | --- | --- |
| Go | 1.27.4 | Official Go release from go.dev |
| PostgreSQL | 18 | Package manager on Linux; EnterpriseDB binaries 18.7-1 on macOS and Windows |

The macOS PostgreSQL zip is a universal build (Intel and
Apple Silicon). The Windows zip is an x64 build and runs under
emulation on Windows on ARM. The macOS and Windows PostgreSQL
download is about 350 MB (the EnterpriseDB zip carries pgAdmin
with it); the Go download is about 70 MB.

The local PostgreSQL the installer starts listens only on
localhost, and its data directory is created with trusted
local authentication, the same as the EnterpriseDB default.

## How it picks the app build

The installer downloads the latest EveSynapse release: GitHub,
then GitLab, then forge.natems.dev (Forgejo). A release is only ever
used when its manifest's signature checks out against the
release keys in `trusted_keys.pem` and the binary matches the
checksum that signed manifest names. The download is checked
to be a program for your platform (ELF on Linux, PE on
Windows, Mach-O on macOS) before anything is installed.

Building from source needs a checkout of the EveSynapse repo
on the machine and `make` on PATH (on macOS, the Xcode Command
Line Tools; on Windows, `make` is not standard, so Download is
the usual choice there).

## Releasing

The installer is versioned on its own; it does not track the
app version. Tag a release (`v1.0.0`, `v1.0.1`, ...) and the
release workflow builds the six installer binaries and
publishes them to the Forgejo release, then the GitHub release.
It publishes only when the checks pass: the tests, and a real
install on Windows and macOS (`.github/workflows/checks.yml`).
When GitHub has no machine free for one of them, start the release
workflow by hand on the tag with `skip_checks`.
The GitHub workflow is the primary builder; the Forgejo
workflow is the fallback, started by hand. A release needs a `FORGEJO_TOKEN`
repository secret (a Forgejo token with repository write scope
for `EveSynapse/evesynapse-installer`).

The installer binaries are not signed. They are fetched over
TLS from the forges; what they install (the EveSynapse app) is
verified against its signed release manifest before it is
installed.

## Syncing from the EveSynapse repo

`setup.sh` (the Linux install script the installer embeds and runs)
was removed from the main EveSynapse repo. The canonical copy now
lives in this repo (`setup.sh`) and is maintained here directly.

One file in this repo is still copied from the
[EveSynapse repo](https://forge.natems.dev/EveSynapse/evesynapse):

- `trusted_keys.pem` is a copy of
  `internal/releasesig/trusted_keys.pem` (the release keys the
  installer checks a downloaded release against).

When `trusted_keys.pem` changes in the EveSynapse repo, copy it in
here:

```
cp <evesynapse-checkout>/internal/releasesig/trusted_keys.pem trusted_keys.pem
```

The tests check the embedded copies match the files beside them.

## Building it yourself

```
go vet ./...
go test ./...
go build -o installer .
```

Cross-builds:

```
for osarch in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
  os="${osarch%/*}"; arch="${osarch#*/}"
  ext=""; [ "$os" = "windows" ] && ext=".exe"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -o "evesynapse-installer-$os-$arch$ext" .
done
```
