#!/usr/bin/env bash
# EveSynapse installer / first-time setup.
#
# Downloads the latest release build for this machine (a signed
# release, and the build verified against the checksum its signed
# manifest names), installs it into
# /opt/evesynapse, installs the systemd service, provisions the
# local PostgreSQL the app runs on (role + database + a
# generated password written into .env), sizes that PostgreSQL's
# memory settings to this machine's RAM (step 3b), and links
# `evesynapse` into /usr/bin so the commands stay short. Re-running
# it is safe: it refreshes the binary and the service unit, provisions
# database pieces that are still missing, leaves alone any PostgreSQL
# setting somebody has chosen, and never overwrites an existing .env
# (it only appends a DATABASE_URL that isn't there yet).
#
# Usage:
#   sudo bash setup.sh                            # install the latest release (recommended)
#   sudo bash deploy/setup.sh                     # the same, run from a checkout
#   sudo bash deploy/setup.sh --build             # production install, built from this checkout
#   sudo bash deploy/setup.sh --build-dev         # provision + build + run the dev server here (local testing only)
#   sudo EVESYNAPSE_UPDATE_PROJECT=you/evesynapse bash deploy/setup.sh   # install from your fork
#   sudo EVESYNAPSE_BINARY=./bin/evesynapse bash deploy/setup.sh      # install a build you made
#   sudo EVESYNAPSE_TUNE_POSTGRES=0 bash deploy/setup.sh             # leave PostgreSQL's memory settings alone
#
# This script ships as a file on every release (setup.sh next to
# the builds), so the recommended install downloads just it from
# the latest release and runs it on its own: no checkout needed.
# Only the two build modes need the checkout they run from.
#
# A release is checked against the release key in the checkout this
# script is run from (internal/releasesig/trusted_keys.pem), so to
# install from a fork, run the fork's copy of this script.
set -euo pipefail

# --- Banner ---
# The EveSynapse bolt, drawn in Braille dots, printed on every run.
# Plain text, no dependencies: it renders in any UTF-8 terminal.
print_banner() {
  cat <<'EOF'
                ⡀
              ⢀⡴⠁
             ⣠⣾⠃
           ⢀⣴⣿⠇
          ⣠⣾⣿⡟
        ⢀⣴⣿⣿⡿
       ⣠⣾⣿⣿⣿⠁
     ⢀⣴⣿⣿⣿⣿⠇ ⣰⣶⣶⣶⣶⡶⠂
    ⠠⠾⠿⠿⠿⠿⠏ ⢰⣿⣿⣿⣿⠟⠁
           ⢀⣿⣿⣿⡿⠋
           ⣾⣿⣿⠟⠁
          ⣼⣿⡿⠋
         ⢰⣿⠟⠁
        ⢠⡿⠋
       ⢀⠞⠁
       ⠈

  EVESYNAPSE
  Lightweight, fast, and comprehensive EVE Online companion.
EOF
}

print_banner

# The GitLab project releases are fetched from. An install
# made before EVESYNAPSE_UPDATE_PROJECT existed carries
# EVESYNAPSE_UPDATE_REPO from the GitHub years; the project
# kept its path in the move, so that value is read as the
# same project's path when the new setting is absent.
PROJECT="${EVESYNAPSE_UPDATE_PROJECT:-${EVESYNAPSE_UPDATE_REPO:-natemsz/evesynapse}}"
API_BASE="${EVESYNAPSE_UPDATE_API_URL:-https://gitlab.com/api/v4}"
API_BASE="${API_BASE%/}"
ENC_PROJECT="$(printf '%s' "$PROJECT" | sed 's|/|%2F|g')"
INSTALL_DIR=/opt/evesynapse
SERVICE_USER=evesynapse
# Dependency versions: the interactive installer passes these
# in (from versions.go, the one place they live); when this
# script is run on its own they default to the same versions.
GO_VERSION="${EVESYNAPSE_GO_VERSION:-1.27.4}"
PG_VERSION="${EVESYNAPSE_PG_VERSION:-16}"
# The link lives in /usr/bin, not /usr/local/bin: updates always
# run under sudo, and sudo's locked-down PATH does not search
# /usr/local/bin on RHEL-family systems.
LINK=/usr/bin/evesynapse

die() { echo "setup: $*" >&2; exit 1; }

# --- Mode ---
# The default installs the latest signed release and needs no
# checkout. --build builds this checkout instead and installs
# that build the production way. --build-dev provisions a local
# database and a dev .env in this checkout, builds the dev
# server and runs it: local testing only.
MODE=release
for arg in "$@"; do
  case "$arg" in
    --build) MODE=build ;;
    --build-dev) MODE=build-dev ;;
    -h|--help)
      cat <<'EOF'
Usage:
  sudo bash setup.sh              install the latest release (recommended)
  sudo bash deploy/setup.sh --build      production install, built from this checkout
  sudo bash deploy/setup.sh --build-dev  provision, build and run the dev server in this checkout (local testing only)
EOF
      exit 0 ;;
    *) die "unknown option: $arg (the modes are --build and --build-dev)" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "run this with sudo: sudo bash $0"
command -v curl >/dev/null || die "curl is required (it downloads the build and checks it)"

case "$(uname -m)" in
  aarch64|arm64) ARCH=arm64 ;;
  x86_64|amd64)  ARCH=amd64 ;;
  *) die "EveSynapse publishes builds for ARM64 and x86-64 machines; this machine is $(uname -m)." ;;
esac

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(dirname "$SCRIPT_DIR")"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# --- Building from this checkout (--build, --build-dev) ---

require_checkout() {
  [ -f "$REPO_ROOT/go.mod" ] && [ -f "$REPO_ROOT/Makefile" ] \
    || die "--$MODE builds from source, so run this script from a checkout of the repo (deploy/setup.sh inside it). Run on its own, with no flag, it installs the latest release instead."
}

# go_ok: is a Go new enough for this tree on PATH? go.mod names
# the version the tree needs.
go_ok() {
  command -v go >/dev/null || return 1
  local want have
  want="$(sed -n 's/^go \([0-9][0-9.]*\).*/\1/p' "$REPO_ROOT/go.mod" | head -1)"
  have="$(go env GOVERSION 2>/dev/null | sed 's/^go//')"
  [ -n "$want" ] && [ -n "$have" ] || return 1
  [ "$(printf '%s\n%s\n' "$want" "$have" | sort -V | head -1)" = "$want" ]
}

# apt_get_update: refresh the apt package lists, once per run.
# A fresh Ubuntu or Debian has empty lists, so an install
# without this fails.
APT_UPDATED=0
apt_get_update() {
  if [ "$APT_UPDATED" = "0" ]; then
    DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null || return 1
    APT_UPDATED=1
  fi
}

# pg_version_ok: is the installed psql PostgreSQL $PG_VERSION
# or newer?
pg_version_ok() {
  local ver
  ver="$(psql --version 2>/dev/null | sed -n 's/.* \([0-9][0-9]*\)\..*/\1/p' | head -1)"
  [ -n "$ver" ] && [ "$ver" -ge "$PG_VERSION" ]
}

# install_postgres: install PostgreSQL from the distro's
# package manager, and check the version is new enough for
# this install. On apt the versioned package is tried first
# (postgresql-16 on Ubuntu 24.04 and Debian 12); where the
# distro does not carry it, the default package is installed
# and its version is checked, so an older PostgreSQL is
# refused plainly instead of installed and found too old later.
install_postgres() {
  if command -v apt-get >/dev/null; then
    apt_get_update || return 1
    if apt-cache show "postgresql-$PG_VERSION" >/dev/null 2>&1; then
      DEBIAN_FRONTEND=noninteractive apt-get install -y "postgresql-$PG_VERSION" >/dev/null || return 1
    else
      DEBIAN_FRONTEND=noninteractive apt-get install -y postgresql >/dev/null || return 1
    fi
  elif command -v dnf >/dev/null; then
    dnf install -y postgresql-server >/dev/null || return 1
  elif command -v pacman >/dev/null; then
    pacman -S --needed --noconfirm postgresql >/dev/null || return 1
  elif command -v zypper >/dev/null; then
    zypper --non-interactive install -y postgresql-server >/dev/null || return 1
  else
    return 1
  fi
  if ! pg_version_ok; then
    echo "the PostgreSQL this machine installs is older than $PG_VERSION; add the PostgreSQL project's packages (https://www.postgresql.org/download/) and run this again" >&2
    return 1
  fi
}

# fetch_go: download the official Go release for this machine
# and put it in /usr/local/go. The distro's Go package is not
# trusted to be new enough for this tree, so the official
# release is fetched whenever the machine's Go is missing or
# too old. The tarball rides over TLS from go.dev, and the
# version is checked after unpacking.
fetch_go() {
  local arch url tmp
  case "$(uname -m)" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64)  arch=amd64 ;;
    *) echo "no official Go release for $(uname -m)" >&2; return 1 ;;
  esac
  url="https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz"
  tmp="$(mktemp -d)"
  echo "Downloading Go $GO_VERSION from go.dev..."
  curl -fsSL "$url" -o "$tmp/go.tar.gz" || { rm -rf "$tmp"; return 1; }
  rm -rf /usr/local/go
  tar -C /usr/local -xzf "$tmp/go.tar.gz" || { rm -rf "$tmp"; return 1; }
  rm -rf "$tmp"
  export PATH="/usr/local/go/bin:$PATH"
}

# ensure_build_tools: install Go and make from the distro's
# packages when the machine lacks them (or the Go it has is too
# old for this tree).
ensure_build_tools() {
  if ! go_ok; then
    echo "Installing Go (this tree needs $(sed -n 's/^go \([0-9][0-9.]*\).*/\1/p' "$REPO_ROOT/go.mod" | head -1) or newer)..."
    fetch_go || die "could not install Go; install Go $GO_VERSION or newer by hand (https://go.dev/dl/) and run this again"
    go_ok || die "the Go this machine now has is still too old for this tree; install a newer one (https://go.dev/dl/) and run this again"
  fi
  if ! command -v make >/dev/null; then
    echo "Installing make..."
    if command -v apt-get >/dev/null; then apt_get_update && DEBIAN_FRONTEND=noninteractive apt-get install -y make >/dev/null || die "could not install make"
    elif command -v dnf >/dev/null; then dnf install -y make >/dev/null || die "could not install make"
    elif command -v pacman >/dev/null; then pacman -S --needed --noconfirm make >/dev/null || die "could not install make"
    elif command -v zypper >/dev/null; then zypper --non-interactive install -y make >/dev/null || die "could not install make"
    else die "make is required to build; install it and run this again"; fi
  fi
}

# unexpire_postgres_account: the postgres account some distro
# packages create (Arch's, for one) is expired, and su refuses
# an expired account, which would kill every su postgres call
# in this script. Clear the expiry; an account without one is
# left exactly as it is.
unexpire_postgres_account() {
  chage -E -1 postgres >/dev/null 2>&1 || true
}

# ensure_password_auth: the app connects over TCP to localhost
# with a password. Some distributions ship PostgreSQL with
# ident authentication for those connections (RHEL family),
# which needs an ident server that is not running here, so the
# app can never sign in. Change just the localhost host lines
# from ident to scram-sha-256 (password), and reload, so the
# password the installer generated is the one that is checked.
# A pg_hba.conf that already uses password auth is untouched.
ensure_password_auth() {
  local hba
  hba="$(su postgres -c "psql -tAc 'SHOW hba_file'" 2>/dev/null)" || return 0
  [ -n "$hba" ] && [ -f "$hba" ] || return 0
  if grep -qE '^host[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+(127\.0\.0\.1/32|::1/128)[[:space:]]+ident' "$hba"; then
    sed -i -E '/^host[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+(127\.0\.0\.1\/32|::1\/128)[[:space:]]+ident/s/ident/scram-sha-256/' "$hba"
    su postgres -c "psql -tAc 'SELECT pg_reload_conf()'" >/dev/null 2>&1 || true
    echo "PostgreSQL now checks a password for localhost connections (was ident)."
  fi
}

# parse_db_url URL: take a postgres:// or postgresql:// URL
# apart into DB_URL_USER, DB_URL_PASSWORD, DB_URL_HOST and
# DB_URL_DB. The password comes back percent-decoded, the way
# the app reads it. Returns non-zero when the URL does not
# parse: no postgres scheme, no user, no host, or no database.
parse_db_url() {
  local rest
  rest="$(printf '%s' "$1" | sed -n 's|^postgres\(ql\)\?://||p')"
  [ -n "$rest" ] || return 1
  rest="${rest%%\?*}" # a query string rides after the database name; it is not part of it
  DB_URL_USER="$(printf '%s' "$rest" | sed -n 's|^\([^:@/]*\).*$|\1|p')"
  DB_URL_PASSWORD="$(printf '%s' "$rest" | sed -n 's|^[^:@/]*:\([^@/]*\)@.*$|\1|p')"
  DB_URL_HOST="$(printf '%s' "$rest" | sed -n 's|^[^@/]*@\[\([^]]*\)\].*$|\1|p')"
  if [ -z "$DB_URL_HOST" ]; then
    DB_URL_HOST="$(printf '%s' "$rest" | sed -n 's|^[^@/]*@\([^:/]*\).*$|\1|p')"
  fi
  DB_URL_DB="$(printf '%s' "$rest" | sed -n 's|^[^/]*/\([^/]*\).*$|\1|p')"
  if [ -n "$DB_URL_PASSWORD" ]; then
    DB_URL_PASSWORD="$(printf '%b' "$(printf '%s' "$DB_URL_PASSWORD" | sed 's/%\([0-9A-Fa-f][0-9A-Fa-f]\)/\\x\1/g')")"
  fi
  [ -n "$DB_URL_USER" ] && [ -n "$DB_URL_HOST" ] && [ -n "$DB_URL_DB" ]
}

# dev_postgres ROLE PASSWORD DATABASE: make sure a local
# PostgreSQL is installed and running, then that ROLE and
# DATABASE exist with PASSWORD as the role's password. Mirrors
# step 2b, plus the pacman install path the production step
# leaves to the operator, which is the path a dev laptop
# usually takes.
dev_postgres() {
  local role="$1" password="$2" dbname="$3"
  unexpire_postgres_account
  if ! command -v psql >/dev/null; then
    echo "Installing PostgreSQL..."
    install_postgres || die "could not install PostgreSQL; install PostgreSQL $PG_VERSION or newer and run this again"
  fi
  if command -v postgresql-setup >/dev/null && [ ! -f /var/lib/pgsql/data/PG_VERSION ]; then
    postgresql-setup --initdb >/dev/null || die "postgresql-setup --initdb failed"
  fi
  if [ -d /var/lib/postgres ] && [ ! -f /var/lib/postgres/data/PG_VERSION ]; then
    install -d -o postgres -g postgres /var/lib/postgres/data 2>/dev/null || true
    su postgres -c "initdb -D /var/lib/postgres/data" >/dev/null || die "initdb failed"
  fi
  if command -v systemctl >/dev/null; then
    systemctl enable --now postgresql >/dev/null 2>&1 || die "could not enable+start postgresql"
  fi
  ensure_password_auth
  su postgres -c "psql -v ON_ERROR_STOP=1 -q" >/dev/null <<SQL || die "could not create the $role database role"
DO \$\$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '$role') THEN
    CREATE ROLE $role LOGIN PASSWORD '$password';
  ELSE
    ALTER ROLE $role PASSWORD '$password';
  END IF;
END
\$\$;
SQL
  su postgres -c "psql -tAc \"SELECT 1 FROM pg_database WHERE datname = '$dbname'\"" | grep -q 1 \
    || su postgres -c "createdb -O $role $dbname" || die "could not create the $dbname database"
}

# run_dev_mode: provision a database and a dev .env in this
# checkout, build the dev server and run it. Local testing
# only: the .env carries DEV_LOGIN=1, which registers the
# /dev-login route on the dev build.
run_dev_mode() {
  require_checkout
  ensure_build_tools
  cd "$REPO_ROOT"
  if [ -f .env ] && grep -q '^DATABASE_URL=' .env; then
    # The .env itself is never touched. A database it names on
    # this machine is still provisioned to match it, so the
    # dev server finds the role and database it connects to;
    # a database on another machine is that machine's business.
    local url
    url="$(sed -n 's/^DATABASE_URL=//p' .env | head -1)"
    url="${url%\"}"; url="${url#\"}"; url="${url%\'}"; url="${url#\'}"
    parse_db_url "$url" \
      || die "could not take apart the DATABASE_URL in this checkout's .env; it should look like postgres://user:password@localhost:5432/database"
    case "$DB_URL_HOST" in
      localhost|127.0.0.1|::1)
        case "$DB_URL_USER" in
          *[!A-Za-z0-9_]*|"") die "the DATABASE_URL in this checkout's .env names the user '$DB_URL_USER', which this script cannot create a role for; use letters, digits and underscores" ;;
        esac
        case "$DB_URL_DB" in
          *[!A-Za-z0-9_]*|"") die "the DATABASE_URL in this checkout's .env names the database '$DB_URL_DB', which this script cannot create; use letters, digits and underscores" ;;
        esac
        [ -n "$DB_URL_PASSWORD" ] \
          || die "the DATABASE_URL in this checkout's .env names the local database '$DB_URL_DB' as '$DB_URL_USER' without a password; add one to the URL and run this again"
        case "$DB_URL_PASSWORD" in
          *\'*) die "the password in this checkout's .env DATABASE_URL contains a single quote, which this script cannot use in its SQL; change the password and run this again" ;;
        esac
        dev_postgres "$DB_URL_USER" "$DB_URL_PASSWORD" "$DB_URL_DB"
        echo "Provisioned the local database '$DB_URL_DB' for role '$DB_URL_USER', as this checkout's .env names it; the file itself is unchanged."
        ;;
      *)
        echo "This checkout's .env names a database on $DB_URL_HOST, not on this machine, so no local database was provisioned for it."
        ;;
    esac
  else
    DEV_PG_PASSWORD="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    dev_postgres evesynapse "$DEV_PG_PASSWORD" evesynapse
    if [ ! -f .env ]; then
      cat > .env <<EOF
# Local dev environment, written by setup.sh --build-dev.
# Local testing only: DEV_LOGIN registers the /dev-login route.
DATABASE_URL=postgres://evesynapse:$DEV_PG_PASSWORD@localhost:5432/evesynapse?sslmode=disable
DEV_LOGIN=1
EVE_CLIENT_ID=
EVE_CLIENT_SECRET=
<redacted>
TOKEN_ENCRYPTION_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
ESI_CONTACT=nate@evesynapse.app
LOG_LEVEL=debug
EOF
      echo "Wrote this checkout's .env for local testing."
    else
      printf '\nDATABASE_URL=postgres://evesynapse:%s@localhost:5432/evesynapse?sslmode=disable\n' "$DEV_PG_PASSWORD" >> .env
      echo "Appended DATABASE_URL to this checkout's .env."
    fi
  fi
  echo "Building the dev server..."
  make assets
  make build-dev
  echo
  echo "Starting the dev server: http://localhost:8080 (sign in at http://localhost:8080/dev-login)."
  echo "Local testing only; stop it with Ctrl-C."
  exec ./bin/evesynapse-dev
}

if [ "$MODE" = "build-dev" ]; then
  run_dev_mode
fi
if [ "$MODE" = "build" ]; then
  require_checkout
  [ -z "${EVESYNAPSE_BINARY:-}" ] || die "--build builds this checkout; it cannot be combined with EVESYNAPSE_BINARY"
  ensure_build_tools
  echo "Building this checkout..."
  (cd "$REPO_ROOT" && make assets && make build)
  EVESYNAPSE_BINARY="$REPO_ROOT/bin/evesynapse"
  export EVESYNAPSE_BINARY
fi

# --- Release signatures ---
# A release's manifest (its version and the checksum of the build) is
# signed with the project's release key, and `evesynapse -update`
# installs nothing that is not. A first install is held to the same
# rule here wherever this machine can check: that takes an OpenSSL
# that verifies Ed25519 signatures (3.0 or newer). On a machine
# without one the script says so and goes by the checksum alone.
# Whether the check is made depends only on this machine, never on
# what the release serves, so a tampered release cannot switch it off.

# can_check_signatures: does this machine's openssl verify a known
# good Ed25519 signature? (The one in RFC 8032, section 7.1, test 2:
# that key's signature over the single byte "r".)
can_check_signatures() {
  command -v openssl >/dev/null && command -v base64 >/dev/null || return 1
  local d="$TMP/sigprobe"
  mkdir -p "$d"
  printf '%s\n' '-----BEGIN PUBLIC KEY-----' \
    'MCowBQYDK2VwAyEAPUAXw+hDiVqStwqnTRt+vJyYLM8uxJaMwM1V8Sr0Zgw=' \
    '-----END PUBLIC KEY-----' > "$d/key.pem"
  printf 'r' > "$d/msg"
  printf '%s' 'kqAJqfDUyrhyDoILX2QlQKKye1QWUD+Ps3YiI+vbadoIWsHkPhWZbkWPNhPQ8R2MOHsurrQwKu6wDSkWErsMAA==' \
    | base64 -d > "$d/sig" 2>/dev/null || return 1
  openssl pkeyutl -verify -pubin -inkey "$d/key.pem" -rawin -in "$d/msg" -sigfile "$d/sig" >/dev/null 2>&1
}

# verify_release_signature MANIFEST SIGFILE KEYSFILE: succeeds when a
# line of SIGFILE is a valid signature over MANIFEST's exact bytes by
# one of the public keys in KEYSFILE. Either file may hold more than
# one (while a key is being replaced); one good pair is enough.
verify_release_signature() {
  local manifest="$1" sigfile="$2" keys="$3" d line key n=0
  d="$(mktemp -d "$TMP/sigcheck.XXXXXX")" || return 1
  # One file per public key: the lines of each PEM block, and nothing
  # of the commentary around them.
  awk -v d="$d" '
    { sub(/\r$/, "") }
    /^-----BEGIN PUBLIC KEY-----$/ { n++; inside = 1 }
    inside { print > (d "/key-" n ".pem") }
    /^-----END PUBLIC KEY-----$/ { inside = 0 }
  ' "$keys"
  ls "$d"/key-*.pem >/dev/null 2>&1 || return 1
  while IFS= read -r line || [ -n "$line" ]; do
    line="$(printf '%s' "$line" | tr -d '[:space:]')"
    [ -n "$line" ] || continue
    n=$((n + 1))
    printf '%s' "$line" | base64 -d > "$d/sig-$n" 2>/dev/null || continue
    for key in "$d"/key-*.pem; do
      # (</dev/null: nothing in this loop may read the signature file
      # the loop itself is reading.)
      if openssl pkeyutl -verify -pubin -inkey "$key" -rawin -in "$manifest" -sigfile "$d/sig-$n" </dev/null >/dev/null 2>&1; then
        return 0
      fi
    done
  done < "$sigfile"
  return 1
}

# pick_release_assets RELEASES_JSON: choose the release a
# fresh install takes, the greatest version whose tag
# carries no suffix, among the releases that are out (not
# upcoming), and set BUNDLE_URL (when latest.json is present),
# MANIFEST_URL, SIG_URL, BINARY_URL and RELEASE_TAG from that
# one release's asset links. GitLab orders its list by release
# date and knows nothing of EveSynapse's channels, so the choice
# is made here, the same way `evesynapse -update` makes it.
pick_release_assets() {
  local json="$1" tsv tag up mu su bu lj best="" bestver=""
  MANIFEST_URL=""; SIG_URL=""; BINARY_URL=""; BUNDLE_URL=""
  tsv="$TMP/releases.tsv"
  awk -v arch="$ARCH" '
    BEGIN { RS = "\"tag_name\":" }
    NR > 1 {
      rec = $0
      if (!match(rec, /"[^"]*"/)) next
      tag = substr(rec, RSTART + 1, RLENGTH - 2)
      upcoming = (rec ~ /"upcoming_release": *true/) ? 1 : 0
      mu = "-"; su = "-"; bu = "-"; lj = "-"
      n = split(rec, parts, "\"name\":\"")
      for (i = 2; i <= n; i++) {
        name = parts[i]; sub(/".*/, "", name)
        if (index(parts[i], "\",\"url\":\"") == 0) continue
        url = parts[i]; sub(/^[^"]*","url":"/, "", url); sub(/".*/, "", url)
        if (name == "latest-" arch ".json") mu = url
        else if (name == "latest-" arch ".json.sig") su = url
        else if (name == "evesynapse-" arch) bu = url
        else if (name == "latest.json") lj = url
      }
      printf "%s\t%d\t%s\t%s\t%s\t%s\n", tag, upcoming, mu, su, bu, lj
    }' "$json" > "$tsv"
  while IFS=$'\t' read -r tag up mu su bu lj; do
    [ "$up" = "0" ] || continue
    [ "$mu" != "-" ] || mu=""; [ "$su" != "-" ] || su=""; [ "$bu" != "-" ] || bu=""; [ "$lj" != "-" ] || lj=""
    case "$tag" in
      *-*) continue ;; # a suffixed tag is a development build
    esac
    { [ -n "$mu" ] || [ -n "$lj" ]; } && [ -n "$bu" ] || continue
    if [ -z "$best" ] || [ "$(printf '%s\n%s\n' "$bestver" "${tag#v}" | sort -V | tail -1)" = "${tag#v}" ]; then
      best="$tag"; bestver="${tag#v}"
      MANIFEST_URL="$mu"; SIG_URL="$su"; BINARY_URL="$bu"; BUNDLE_URL="$lj"
    fi
  done < "$tsv"
  [ -n "$best" ] || return 1
  RELEASE_TAG="$best"
}

# --- 1. Get the binary: a signed release, verified against its checksum ---
if [ -n "${EVESYNAPSE_BINARY:-}" ]; then
  [ -f "$EVESYNAPSE_BINARY" ] || die "EVESYNAPSE_BINARY=$EVESYNAPSE_BINARY does not exist"
  cp "$EVESYNAPSE_BINARY" "$TMP/evesynapse"
  echo "Installing your local build from $EVESYNAPSE_BINARY (you built it, so no checksum check)."
else
  echo "Downloading the latest $ARCH build from $PROJECT..."
  curl -fsSL "$API_BASE/projects/$ENC_PROJECT/releases?per_page=100" -o "$TMP/releases.json" \
    || die "could not reach the releases of $PROJECT"
  pick_release_assets "$TMP/releases.json" \
    || die "no published release of $PROJECT carries a build for this machine; not installing"
  echo "The latest release is $RELEASE_TAG."
  if [ -n "${BUNDLE_URL:-}" ]; then
    # One signed latest.json covers every platform.
    curl -fsSL "$BUNDLE_URL" -o "$TMP/bundle.json" || die "could not reach the release information of $RELEASE_TAG"
    sed -n 's|.*"manifest":"\([A-Za-z0-9+/=]*\)".*|\1|p' "$TMP/bundle.json" | base64 -d > "$TMP/manifest.json" \
      || die "the release information of $RELEASE_TAG could not be read"
    [ -s "$TMP/manifest.json" ] || die "the release information of $RELEASE_TAG could not be read"
    sed -n 's/.*"signatures":\[\([^]]*\)\].*/\1/p' "$TMP/bundle.json" | tr ',' '\n' | tr -d '"' > "$TMP/manifest.json.sig"
  else
    curl -fsSL "$MANIFEST_URL" -o "$TMP/manifest.json" || die "could not reach the manifest of $RELEASE_TAG"
  fi
  # The signature is checked before anything in the manifest is read
  # and before the build is downloaded.
  if can_check_signatures; then
    KEYS="$REPO_ROOT/internal/releasesig/trusted_keys.pem"
    if [ ! -f "$KEYS" ]; then
      # Run on its own, outside a checkout: take the key from the project.
      KEYS="$TMP/trusted_keys.pem"
      curl -fsSL "https://gitlab.com/$PROJECT/-/raw/main/internal/releasesig/trusted_keys.pem" -o "$KEYS" \
        || die "could not fetch the release key of $PROJECT, so its release cannot be checked; not installing"
    fi
    grep -q '^-----BEGIN PUBLIC KEY-----' "$KEYS" \
      || die "$KEYS holds no release key, so the release cannot be checked; not installing"
    if [ -z "${BUNDLE_URL:-}" ]; then
      [ -n "$SIG_URL" ] \
        || die "the latest release of $PROJECT is not signed; not installing"
      curl -fsSL "$SIG_URL" -o "$TMP/manifest.json.sig" \
        || die "the signature of $RELEASE_TAG could not be fetched; not installing"
    fi
    verify_release_signature "$TMP/manifest.json" "$TMP/manifest.json.sig" "$KEYS" \
      || die "the latest release of $PROJECT is not signed with the release key in $KEYS; not installing. (To install from a fork, run the fork's own copy of this script.)"
    echo "The release's signature checks out."
  else
    echo "NOTE: this machine's OpenSSL cannot check Ed25519 signatures (that takes OpenSSL 3.0 or newer),"
    echo "      so the release's signature is NOT checked here, only the build's checksum."
  fi
  VERSION="$(sed -n 's/.*"version":"\([^"]*\)".*/\1/p' "$TMP/manifest.json")"
  if [ -n "${BUNDLE_URL:-}" ]; then
    SHA="$(sed -n "s/.*\"$ARCH\":\"\([0-9a-f]*\)\".*/\1/p" "$TMP/manifest.json")"
  else
    SHA="$(sed -n 's/.*"sha256":"\([0-9a-f]*\)".*/\1/p' "$TMP/manifest.json")"
  fi
  [ -n "$SHA" ] || die "the latest release of $PROJECT has no readable checksum; not installing"
  curl -fsSL "$BINARY_URL" -o "$TMP/evesynapse"
  echo "$SHA  $TMP/evesynapse" | sha256sum -c - >/dev/null || die "the download did not match its published checksum; not installing"
  echo "Verified EveSynapse v$VERSION ($ARCH) against its published checksum."
fi

# --- 2. Service user, install dir, binary, short link ---
id "$SERVICE_USER" >/dev/null 2>&1 || useradd --system --home-dir "$INSTALL_DIR" --shell /bin/false "$SERVICE_USER"
SERVICE_GROUP="$(id -gn "$SERVICE_USER")"
mkdir -p "$INSTALL_DIR"
# The program and the directory it lives in belong to root, never
# to the service account. Root runs this program for
# `evesynapse -update`, so an account that could replace it, or
# anything else in this directory, could have its own code run as
# root. The service only reads from here; its one writable place
# is the runtime directory the unit gives it (/run/evesynapse).
# Re-running this script moves an older install to this layout.
chown root:root "$INSTALL_DIR"
chmod 0755 "$INSTALL_DIR"
# Install under a temp name and rename into place, so a running
# server is never overwritten mid-write (it picks the new build
# up on its next restart).
install -m 0755 -o root -g root "$TMP/evesynapse" "$INSTALL_DIR/.evesynapse.new"
mv -f "$INSTALL_DIR/.evesynapse.new" "$INSTALL_DIR/evesynapse"
ln -sf "$INSTALL_DIR/evesynapse" "$LINK"
# An older setup put the link in /usr/local/bin, where sudo can't
# see it; retire that one so there's a single canonical link.
if [ -L /usr/local/bin/evesynapse ] && [ "$(readlink /usr/local/bin/evesynapse)" = "$INSTALL_DIR/evesynapse" ]; then
  rm -f /usr/local/bin/evesynapse
fi
command -v restorecon >/dev/null && restorecon "$INSTALL_DIR/evesynapse" || true
echo "Installed the program to $INSTALL_DIR/evesynapse (run it as plain \`evesynapse\`)."

# --- 2b. PostgreSQL (the app's database) ---
# Install + initialize + enable PostgreSQL when it's missing,
# then make sure the evesynapse role and database exist. The
# role's password is generated once and written to .env below
# (readable only by root and the service); an install that
# already has a DATABASE_URL in its .env is left completely
# alone, this step never rotates a password or drops a database.
PG_PASSWORD=""
# An existing database given to the interactive installer needs no
# local provisioning: its DATABASE_URL is written in step 3 below.
#
# EVESYNAPSE_PROVISION_DB=1 is the interactive installer asking for
# a database on this machine even though .env names another one (or
# only the template's placeholder): the connection is then replaced.
PROVISION_DB="${EVESYNAPSE_PROVISION_DB:-0}"

# pg_server_missing: psql alone can be just the client package.
pg_server_missing() {
  command -v psql >/dev/null || return 0
  if command -v systemctl >/dev/null; then
    systemctl cat postgresql.service >/dev/null 2>&1 || return 0
  fi
  return 1
}

if [ -z "${EVESYNAPSE_DATABASE_URL:-}" ] && { [ "$PROVISION_DB" = "1" ] || ! grep -qs '^DATABASE_URL=' "$INSTALL_DIR/.env" 2>/dev/null; }; then
  if pg_server_missing; then
    echo "Installing PostgreSQL..."
    install_postgres || die "could not install PostgreSQL; install PostgreSQL $PG_VERSION or newer and run this again"
  fi
  if command -v psql >/dev/null; then
    if command -v postgresql-setup >/dev/null && [ ! -f /var/lib/pgsql/data/PG_VERSION ]; then
      postgresql-setup --initdb >/dev/null || die "postgresql-setup --initdb failed"
    fi
    # Arch packages the server without creating its data directory.
    if command -v pacman >/dev/null && [ ! -f /var/lib/postgres/data/PG_VERSION ]; then
      su postgres -c "initdb -D /var/lib/postgres/data --encoding=UTF8 --locale=C.UTF-8 --auth-local=peer --auth-host=scram-sha-256" >/dev/null \
        || die "could not initialize the PostgreSQL data directory"
    fi
    if command -v systemctl >/dev/null; then
      systemctl enable --now postgresql >/dev/null 2>&1 || die "could not enable+start postgresql"
    fi
    PG_VERSION_NUM="$(su postgres -c "psql -tAc 'SHOW server_version_num'" 2>/dev/null | tr -d '[:space:]')"
    case "$PG_VERSION_NUM" in
      ''|*[!0-9]*) die "could not reach the PostgreSQL server on this machine" ;;
    esac
    [ "$PG_VERSION_NUM" -ge 160000 ] \
      || die "EveSynapse needs PostgreSQL 16 or newer, and this machine has $PG_VERSION_NUM. Install a newer PostgreSQL, or give the installer a database you already have."
    ensure_password_auth
    PG_PASSWORD="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    unexpire_postgres_account
    # Create the role when missing; when it already exists (a
    # re-run of setup whose .env lost its DATABASE_URL), reset
    # the password to the fresh one so the .env about to be
    # written always matches the role.
    su postgres -c "psql -v ON_ERROR_STOP=1 -q" >/dev/null <<SQL || die "could not create the evesynapse database role"
DO \$\$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'evesynapse') THEN
    CREATE ROLE evesynapse LOGIN PASSWORD '$PG_PASSWORD';
  ELSE
    ALTER ROLE evesynapse PASSWORD '$PG_PASSWORD';
  END IF;
END
\$\$;
SQL
    if ! su postgres -c "psql -tAc \"SELECT 1 FROM pg_database WHERE datname = 'evesynapse'\"" | grep -q 1; then
      su postgres -c "createdb -O evesynapse evesynapse" || die "could not create the evesynapse database"
      # The installer looks for this line: only a database it made is
      # deleted by an uninstall.
      echo "Created the database 'evesynapse'."
    fi
    echo "PostgreSQL ready: database 'evesynapse' owned by role 'evesynapse'."
  else
    die "no PostgreSQL tools found on this machine; install PostgreSQL $PG_VERSION or newer and run this again"
  fi
fi

# --- 3. Configuration (an existing .env is never overwritten) ---
# The token-encryption modes, printed where the choice is made.
# This changes no setting; it makes sure the operator has seen that
# the stronger option exists (see "Token encryption" in the README).
print_token_key_modes() {
  cat <<EOF

Token encryption - how the stored EVE login tokens are protected.
Three modes (TOKEN_KEY_PROVIDER in .env):
  1. No key (none): tokens are stored unencrypted. Fine for a
     throwaway local test; never for an instance reachable from
     the web.
  2. A key in .env (env, the TOKEN_ENCRYPTION_KEY setup
     generates): encrypts the tokens, but the key sits on this
     machine beside the database, so it only protects against a
     stolen copy of the database itself.
  3. A key service (http): STRONGLY RECOMMENDED for any instance
     reachable from the web - the key is wrapped by a KMS and
     fetched at startup, so no usable key is stored on this
     machine at all. A free reference key service (a Cloudflare
     Worker you run in your own account) is at:
       https://gitlab.com/natemsz/cloudflare-kms
EOF
}

if [ -f "$INSTALL_DIR/.env" ]; then
  echo "Keeping your existing $INSTALL_DIR/.env."
  # Encrypting the stored EVE tokens is the operator's switch to
  # flip on an existing install: once on, the key has to be kept,
  # and an older build can no longer read the database's tokens.
  if ! grep -q '^TOKEN_ENCRYPTION_KEY=' "$INSTALL_DIR/.env" && ! grep -q '^TOKEN_KEY_PROVIDER=' "$INSTALL_DIR/.env"; then
    echo "NOTE: this install stores its characters' EVE login tokens unencrypted."
    echo "      To encrypt them, add this line to $INSTALL_DIR/.env and restart:"
    echo "        TOKEN_ENCRYPTION_KEY=\$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    echo "      Keep that value with your backups (see \"Token encryption\" in the README)."
  fi
  if ! grep -q '^TOKEN_KEY_PROVIDER=' "$INSTALL_DIR/.env"; then
    print_token_key_modes
  fi
else
  if [ -f "$REPO_ROOT/.env.example" ]; then
    cp "$REPO_ROOT/.env.example" "$INSTALL_DIR/.env"
  else
    curl -fsSL "https://gitlab.com/$PROJECT/-/raw/main/.env.example" -o "$INSTALL_DIR/.env" \
      || die "could not fetch .env.example; create $INSTALL_DIR/.env by hand (see the README)"
  fi
  if ! grep -q '^EVESYNAPSE_UPDATE_PROJECT=' "$INSTALL_DIR/.env"; then
    printf '\n# Which GitLab project (group/project) the updater checks for new versions.\nEVESYNAPSE_UPDATE_PROJECT=%s\n' "$PROJECT" >> "$INSTALL_DIR/.env"
  fi
  # A fresh install encrypts the EVE tokens it stores from the
  # first sign-in on.
  if ! grep -q '^TOKEN_ENCRYPTION_KEY=' "$INSTALL_DIR/.env"; then
    printf '\n# Encrypts the EVE login tokens stored in the database (generated by setup).\n# Keep this value with your backups: without it the stored tokens cannot be\n# read and every character has to sign in again.\nTOKEN_ENCRYPTION_KEY=%s\n' "$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" >> "$INSTALL_DIR/.env"
  fi
  echo "Wrote $INSTALL_DIR/.env, it needs your EVE app credentials before the first start (below)."
  print_token_key_modes
fi
# Fresh installs get their database connection written in; an
# install whose .env predates Postgres (a SQLite-era box) gets
# DATABASE_URL appended, pointing at the role/database above.
# The template .env carries a password-less DATABASE_URL as a
# placeholder; that is not a setting the operator chose, so a
# locally provisioned password replaces it. A DATABASE_URL that
# already carries a password is the operator's, and is left
# alone. Without this, the app reads the placeholder, connects
# with no password, and never starts.
if [ -n "$PG_PASSWORD" ]; then
  if grep -q '^DATABASE_URL=' "$INSTALL_DIR/.env"; then
    if [ "$PROVISION_DB" = "1" ] || grep -q '^DATABASE_URL=postgres://[^:]*@' "$INSTALL_DIR/.env"; then
      sed -i "s|^DATABASE_URL=.*|DATABASE_URL=postgres://evesynapse:${PG_PASSWORD}@localhost:5432/evesynapse?sslmode=disable|" "$INSTALL_DIR/.env"
      echo "Wrote DATABASE_URL to $INSTALL_DIR/.env."
    fi
  else
    printf '\n# Postgres connection (generated by setup; the password is only stored here).\nDATABASE_URL=postgres://evesynapse:%s@localhost:5432/evesynapse?sslmode=disable\n' "$PG_PASSWORD" >> "$INSTALL_DIR/.env"
    echo "Wrote DATABASE_URL to $INSTALL_DIR/.env."
  fi
fi
# --- Interactive installer inputs ---
# The interactive installer (deploy/installer) passes the operator's
# answers through EVESYNAPSE_* variables. Each one is only written
# when set and when the key is not already in .env, so a re-run never
# overwrites a value the operator set by hand. The one exception is
# a database connection given for this run: it is an explicit choice
# and replaces the old line, so the steps below act on the right
# database.
if [ -n "${EVESYNAPSE_DATABASE_URL:-}" ]; then
  sed -i '/^DATABASE_URL=/d' "$INSTALL_DIR/.env"
fi
if [ -n "${EVESYNAPSE_DATABASE_URL:-}" ] && ! grep -q '^DATABASE_URL=' "$INSTALL_DIR/.env"; then
  printf '\n# Postgres connection (given to the interactive installer).\nDATABASE_URL=%s\n' "$EVESYNAPSE_DATABASE_URL" >> "$INSTALL_DIR/.env"
  echo "Wrote DATABASE_URL to $INSTALL_DIR/.env."
fi
if [ -n "${EVESYNAPSE_EVE_CLIENT_ID:-}" ] && ! grep -q '^EVE_CLIENT_ID=' "$INSTALL_DIR/.env"; then
  printf '\n# EVE Online application client ID (given to the interactive installer).\nEVE_CLIENT_ID=%s\n' "$EVESYNAPSE_EVE_CLIENT_ID" >> "$INSTALL_DIR/.env"
fi
if [ -n "${EVESYNAPSE_EVE_CLIENT_SECRET:-}" ] && ! grep -q '^EVE_CLIENT_SECRET=' "$INSTALL_DIR/.env"; then
  printf '\n# EVE Online application client secret (given to the interactive installer).\nEVE_CLIENT_SECRET=%s\n' "$EVESYNAPSE_EVE_CLIENT_SECRET" >> "$INSTALL_DIR/.env"
fi
if [ -n "${EVESYNAPSE_ESI_CONTACT:-}" ] && ! grep -q '^ESI_CONTACT=' "$INSTALL_DIR/.env"; then
  printf '\n# Contact email CCP sees for the EVE application (given to the interactive installer).\nESI_CONTACT=%s\n' "$EVESYNAPSE_ESI_CONTACT" >> "$INSTALL_DIR/.env"
fi
# The service reads .env (through its group) but cannot change it:
# the updater takes its download address from this file, so it is
# root's to edit, like the program beside it.
chown "root:$SERVICE_GROUP" "$INSTALL_DIR/.env"
chmod 640 "$INSTALL_DIR/.env"

# --- 3b. PostgreSQL memory settings ---
# PostgreSQL ships set up for a machine with almost no memory: 128 MB
# of its own cache however much RAM there is. On a machine with room,
# three settings are raised here so the whole EveSynapse database
# (a few hundred MB) is served from memory:
#
#   shared_buffers            an eighth of the RAM, at most 2 GB
#   effective_cache_size      two thirds of the RAM (a planning hint;
#                             it reserves nothing)
#   shared_preload_libraries  pg_prewarm, which reloads what was in the
#                             cache after a restart
#
# Each is changed only while it is still as PostgreSQL shipped it and
# nobody has set it with ALTER SYSTEM, so a value somebody chose is
# never replaced, and running this again changes nothing. Only a PostgreSQL on this machine is touched: one
# reached over the network is its operator's to tune. A machine with
# under 2 GB of RAM is left alone. EVESYNAPSE_TUNE_POSTGRES=0 skips the
# whole step.
#
# The first and third only take effect when PostgreSQL restarts. With
# EveSynapse not running (a first install) it is restarted here; with
# it running, the restart is left to you and the command is printed.

# pg_sql runs the SQL on its standard input as PostgreSQL's superuser
# and prints bare values.
pg_sql() { su postgres -c "psql -tAq -v ON_ERROR_STOP=1" 2>/dev/null; }

# pg_memory_plan MEM_MB prints "SHARED_BUFFERS_MB EFFECTIVE_CACHE_MB" for
# a machine with that much RAM, and fails for one with under 2 GB,
# which is left as PostgreSQL shipped it. An eighth of the RAM is well
# under the quarter PostgreSQL's own documentation suggests, because
# this machine runs EveSynapse too; 2 GB is several times the size of
# the database, so more would hold nothing.
pg_memory_plan() {
  local mem="$1" buffers
  [ "$mem" -ge 2000 ] || return 1
  buffers=$((mem / 8))
  [ "$buffers" -le 2048 ] || buffers=2048
  echo "$buffers $((mem * 2 / 3))"
}

# pg_chosen NAME: has somebody (or an earlier run of this script) set
# NAME with ALTER SYSTEM? That is so from the moment it is written,
# restarted or not.
pg_chosen() {
  echo "SELECT 1 FROM pg_file_settings WHERE name = '$1' AND sourcefile LIKE '%postgresql.auto.conf'" | pg_sql | grep -q 1
}

tune_postgres() {
  if [ "${EVESYNAPSE_TUNE_POSTGRES:-1}" = "0" ]; then
    echo "Leaving PostgreSQL's memory settings alone (EVESYNAPSE_TUNE_POSTGRES=0)."
    return 0
  fi
  command -v psql >/dev/null || return 0
  if grep -qs '^DATABASE_URL=' "$INSTALL_DIR/.env" \
    && ! grep -qsE '^DATABASE_URL=[^#]*@(localhost|127\.0\.0\.1|\[::1\])[:/]' "$INSTALL_DIR/.env"; then
    return 0 # the database is on another machine
  fi
  unexpire_postgres_account
  echo 'SELECT 1' | pg_sql >/dev/null || return 0 # no local server this script can administer

  local mem_mb plan buffers_mb cache_mb changed="" data_dir pending
  echo 'SELECT pg_reload_conf()' | pg_sql >/dev/null || true
  mem_mb="$(awk '/^MemTotal:/ { print int($2 / 1024) }' /proc/meminfo 2>/dev/null || true)"
  if [ -z "$mem_mb" ] || ! plan="$(pg_memory_plan "$mem_mb")"; then
    echo "PostgreSQL's memory settings are left at their defaults (this machine has under 2 GB of RAM)."
    return 0
  fi
  buffers_mb="${plan% *}"
  cache_mb="${plan#* }"

  # shared_buffers: 16384 pages of 8 kB is the 128 MB every new
  # PostgreSQL is created with.
  if ! pg_chosen shared_buffers \
    && [ "$(echo "SELECT setting FROM pg_settings WHERE name = 'shared_buffers'" | pg_sql)" = "16384" ]; then
    echo "ALTER SYSTEM SET shared_buffers = '${buffers_mb}MB'" | pg_sql \
      && changed="$changed shared_buffers=${buffers_mb}MB"
  fi
  if ! pg_chosen effective_cache_size \
    && [ "$(echo "SELECT source FROM pg_settings WHERE name = 'effective_cache_size'" | pg_sql)" = "default" ]; then
    echo "ALTER SYSTEM SET effective_cache_size = '${cache_mb}MB'" | pg_sql \
      && changed="$changed effective_cache_size=${cache_mb}MB"
  fi
  if ! pg_chosen shared_preload_libraries && [ -z "$(echo 'SHOW shared_preload_libraries' | pg_sql)" ]; then
    # pg_prewarm comes in PostgreSQL's contrib package. Naming a
    # library that is not installed would stop PostgreSQL starting, so
    # it is only named once it is known to be there.
    if ! echo "SELECT 1 FROM pg_available_extensions WHERE name = 'pg_prewarm'" | pg_sql | grep -q 1; then
      if command -v dnf >/dev/null && rpm -q postgresql-server >/dev/null 2>&1; then
        dnf install -y postgresql-contrib >/dev/null 2>&1 || true
      elif command -v apt-get >/dev/null; then
        apt_get_update >/dev/null 2>&1 || true
        DEBIAN_FRONTEND=noninteractive apt-get install -y "postgresql-contrib-$PG_VERSION" >/dev/null 2>&1 \
          || DEBIAN_FRONTEND=noninteractive apt-get install -y postgresql-contrib >/dev/null 2>&1 || true
      elif command -v zypper >/dev/null; then
        zypper --non-interactive install -y postgresql-contrib >/dev/null 2>&1 || true
      fi
    fi
    if echo "SELECT 1 FROM pg_available_extensions WHERE name = 'pg_prewarm'" | pg_sql | grep -q 1; then
      echo "ALTER SYSTEM SET shared_preload_libraries = 'pg_prewarm'" | pg_sql \
        && changed="$changed shared_preload_libraries=pg_prewarm"
    else
      echo "NOTE: pg_prewarm is not installed (it is in PostgreSQL's contrib package), so the"
      echo "      database's cache will not be reloaded after a restart. Everything else works."
    fi
  fi

  echo 'SELECT pg_reload_conf()' | pg_sql >/dev/null || true
  # Is PostgreSQL running with something other than what is now
  # written down for it? (From this run, or from an earlier one that
  # left the restart for later.)
  pending="$(pg_sql <<'SQL' || true
SELECT count(*) FROM pg_file_settings f
WHERE f.sourcefile LIKE '%postgresql.auto.conf'
  AND ((f.name = 'shared_preload_libraries' AND f.setting IS DISTINCT FROM current_setting('shared_preload_libraries'))
    OR (f.name = 'shared_buffers' AND pg_size_bytes(f.setting) <> (SELECT s.setting::bigint * 8192 FROM pg_settings s WHERE s.name = 'shared_buffers')))
SQL
)"
  if [ -z "$changed" ] && [ "${pending:-0}" = "0" ]; then
    echo "PostgreSQL's memory settings are already set; nothing changed."
    return 0
  fi
  [ -z "$changed" ] || echo "PostgreSQL memory settings for this machine's ${mem_mb} MB of RAM:$changed"
  [ "${pending:-0}" != "0" ] || return 0

  if ! command -v systemctl >/dev/null; then
    echo "NOTE: restart PostgreSQL for those settings to take effect."
    return 0
  fi
  if systemctl is-active --quiet evesynapse; then
    echo "NOTE: they take effect when PostgreSQL restarts, which drops the site's connections for a"
    echo "      few seconds. When it suits you:"
    echo "        sudo systemctl restart postgresql && sudo systemctl restart evesynapse"
    return 0
  fi
  # A PostgreSQL this script did not install may run under another
  # unit name (postgresql-16, from the PostgreSQL project's own
  # packages). The settings are written; the restart is its owner's.
  if ! systemctl cat postgresql >/dev/null 2>&1; then
    echo "NOTE: restart PostgreSQL for those settings to take effect (its service is not called"
    echo "      'postgresql' here, so this script leaves that to you)."
    return 0
  fi
  data_dir="$(echo 'SHOW data_directory' | pg_sql || true)"
  if systemctl restart postgresql >/dev/null 2>&1 && echo 'SELECT 1' | pg_sql >/dev/null; then
    echo "PostgreSQL restarted with the new settings."
    return 0
  fi
  # It did not come back. Take out what this run put in and start it
  # as it was: a working database matters more than a tuned one.
  if [ -n "$data_dir" ] && [ -f "$data_dir/postgresql.auto.conf" ]; then
    sed -i -E '/^(shared_buffers|effective_cache_size|shared_preload_libraries) *=/d' "$data_dir/postgresql.auto.conf"
  fi
  systemctl restart postgresql >/dev/null 2>&1 || die "PostgreSQL did not start with the new memory settings, and did not start again without them; see: journalctl -u postgresql"
  echo "NOTE: PostgreSQL did not start with the new memory settings, so they were taken out again"
  echo "      and it is running as before. Run this script with EVESYNAPSE_TUNE_POSTGRES=0 to skip them."
}
tune_postgres

# --- 4. systemd service ---
if command -v systemctl >/dev/null; then
  if [ -f "$SCRIPT_DIR/evesynapse.service" ]; then
    cp "$SCRIPT_DIR/evesynapse.service" /etc/systemd/system/evesynapse.service
  else
    curl -fsSL "https://gitlab.com/$PROJECT/-/raw/main/deploy/evesynapse.service" -o /etc/systemd/system/evesynapse.service
  fi
  systemctl daemon-reload
  systemctl enable evesynapse >/dev/null 2>&1 || true
  if systemctl is-active --quiet evesynapse; then
    echo "Service installed. It's running the previous build right now; apply this one with: sudo systemctl restart evesynapse"
  else
    # An older install kept the server's pidfile in the install
    # directory; it lives in /run/evesynapse now. With nothing
    # running, the old one is only a stale leftover.
    rm -f "$INSTALL_DIR/evesynapse.pid"
    echo "Service installed and set to start at boot."
  fi
else
  echo "No systemd on this machine, start it by hand with: $LINK"
fi

cat <<EOF

Almost there. EveSynapse still needs its EVE sign-in settings:

  1. Register an app at https://developers.eveonline.com and set its
     callback to the address you'll use, e.g. https://your-host/auth/callback
  2. Put that client ID and secret (and the same callback URL) in
     $INSTALL_DIR/.env
  3. Start it:  sudo systemctl start evesynapse
     then open your address and sign in with EVE.

Its data lives in PostgreSQL (the setup created the database and
wrote the connection into $INSTALL_DIR/.env as DATABASE_URL).
Back it up with:  pg_dump evesynapse > backup.sql

Updating from then on is one command:  sudo evesynapse -update
It picks the right build for this machine and only downloads when
a newer version exists.
EOF
