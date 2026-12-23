#!/usr/bin/env bash
# check-install.sh <installer>
#
# Installs EveSynapse on this machine the way a person would, with
# every default taken, and expects the site to answer:
#   - after a new install
#   - from the login item alone, as after a restart
#   - on Windows and macOS, from the Start menu or the app alone
#   - there, after a move from a folder like Downloads to the usual one
#   - after a repair of an install with files lost and renamed
#   - after another install over the running one, with starting by
#     itself turned off
#   - after an uninstall that keeps the data, and one more install
# Last it uninstalls everything, and expects only a file of the
# person's own to be left.
#
# On Linux it has to run as root.
set -euo pipefail

installer="$1"
log="$RUNNER_TEMP/install.log"
plist="$HOME/Library/LaunchAgents/app.evesynapse.plist"
run_key='HKCU\Software\Microsoft\Windows\CurrentVersion\Run'
unit=/etc/systemd/system/evesynapse.service
exe=""
if [ "$RUNNER_OS" = Windows ]; then exe=.exe; fi
from=""
# On Windows and macOS the first install goes where an earlier installer
# would have put it, in a folder with a name like people give them. The
# installer itself is run somewhere else, and leaves nothing there.
old="$RUNNER_TEMP/Tom & Jo's 100% check"
from="$RUNNER_TEMP/run from here"
mkdir -p "$from"
case "$RUNNER_OS" in
  Linux) dir=/opt/evesynapse ;;
  Windows)
    dir="$old"
    local_data="$RUNNER_TEMP/Tom & Jo 100% data" # an account can have such a name
    usual="$local_data/Programs/EveSynapse"
    mkdir -p "$old" "$local_data"
    LOCALAPPDATA="$(cygpath -w "$local_data")"
    EVESYNAPSE_INSTALL_DIR="$(cygpath -w "$old")"
    export LOCALAPPDATA EVESYNAPSE_INSTALL_DIR
    launcher="$APPDATA/Microsoft/Windows/Start Menu/Programs/EveSynapse.lnk" ;;
  macOS)
    dir="$old"
    usual="$HOME/Library/Application Support/EveSynapse"
    mkdir -p "$old"
    export EVESYNAPSE_INSTALL_DIR="$old"
    launcher="$HOME/Applications/EveSynapse.app" ;;
esac

# The runner image sets these for its own PostgreSQL, and Git Bash
# may set USER, which Windows itself does not.
unset PGUSER PGPASSWORD PGDATA PGBIN PGROOT PGHOST PGPORT
if [ "$RUNNER_OS" = Windows ]; then unset USER; fi

export EVESYNAPSE_SOURCE=download
export EVESYNAPSE_EVE_CLIENT_ID= EVESYNAPSE_EVE_CLIENT_SECRET= EVESYNAPSE_ESI_CONTACT=

fail() {
  for f in "$log" "$dir/postgres/pg_ctl.log" "$dir/postgres/postgres.log" "$dir/evesynapse.log"; do
    if [ -f "$f" ]; then echo "--- $f"; tr '\r' '\n' < "$f" | grep -v -E '^ *[0-9]+%$' | tail -n 40; fi
  done
  if [ "$RUNNER_OS" = Linux ]; then journalctl -u evesynapse -n 40 --no-pager || true; fi
  ls -la "$dir" || true
  echo "FAILED: $1"
  exit 1
}

# run_installer fails when the installer has not ended in ten
# minutes: a hung install must say so, not time out quietly.
run_installer() {
  (cd "$from" && exec "$installer" "$@" > "$log" 2>&1 < /dev/null) &
  local pid=$!
  for _ in $(seq 600); do
    kill -0 "$pid" 2> /dev/null || break
    sleep 1
  done
  if kill -0 "$pid" 2> /dev/null; then fail "The installer was still running after ten minutes."; fi
  if ! wait "$pid"; then fail "The installer stopped with an error."; fi
  tr '\r' '\n' < "$log" | grep -v -E '^ *[0-9]+%$' | sed -n '/^\[1\//,$p'
}

site_answers() { curl -fsS -m 5 http://127.0.0.1:8080/healthz > /dev/null 2>&1; }

wait_for_site() {
  for _ in $(seq 60); do
    if site_answers; then echo "The site answers."; return; fi
    sleep 2
  done
  fail "The site did not answer within two minutes."
}

stop_all() {
  case "$RUNNER_OS" in
    Linux)
      systemctl stop evesynapse postgresql
      return ;;
    Windows) taskkill //F //IM evesynapse.exe > /dev/null 2>&1 || true ;;
    macOS)
      launchctl unload "$plist" 2> /dev/null || true
      pkill -x evesynapse || true ;;
  esac
  "$dir/postgres/pgsql/bin/pg_ctl" -D "$dir/postgres/data" -m fast stop
}

has_login_item() {
  case "$RUNNER_OS" in
    Linux) [ "$(systemctl is-enabled evesynapse 2> /dev/null)" = enabled ] ;;
    Windows) reg query "$run_key" //v EveSynapse > /dev/null 2>&1 ;;
    macOS) [ -f "$plist" ] ;;
  esac
}

start_from_login_item() {
  case "$RUNNER_OS" in
    Linux) systemctl start postgresql evesynapse ;;
    # What Windows does with the entry when someone signs in.
    Windows) MSYS_NO_PATHCONV=1 powershell -NoProfile -Command "(New-Object -ComObject WScript.Shell).Run((Get-ItemProperty 'HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Run').EveSynapse)" ;;
    macOS) launchctl load "$plist" ;;
  esac
}

start_from_launcher() {
  case "$RUNNER_OS" in
    Windows) MSYS_NO_PATHCONV=1 powershell -NoProfile -Command 'Invoke-Item -LiteralPath (Join-Path $env:APPDATA "Microsoft\Windows\Start Menu\Programs\EveSynapse.lnk")' ;;
    macOS) open "$launcher" ;;
  esac
}

# in_database runs one statement in the app's database.
in_database() { "$dir/postgres/pgsql/bin/psql" -h localhost -U postgres -d evesynapse -v ON_ERROR_STOP=1 -qtAc "$1"; }

token_key() { grep '^TOKEN_ENCRYPTION_KEY=' "$dir/.env"; }

# damage does what people do by accident, all at once.
damage() {
  if [ "$RUNNER_OS" = Linux ]; then
    su postgres -c "psql -qc \"ALTER ROLE evesynapse PASSWORD 'not the one in the settings'\""
  fi
  stop_all
  rm "$dir/evesynapse$exe"
  sed -i.bak 's/^EVE_CALLBACK_URL=/EVE_CALLBACK_ULR=/' "$dir/.env"
  rm "$dir/.env.bak"
  mv "$dir/.env" "$dir/.env.txt"
  case "$RUNNER_OS" in
    Linux)
      rm "$unit"
      systemctl daemon-reload
      userdel evesynapse
      chmod 700 "$dir" ;;
    Windows)
      reg delete "$run_key" //v EveSynapse //f > /dev/null
      rm "$dir/postgres/pgsql/bin/psql.exe" "$launcher"
      MSYS_NO_PATHCONV=1 icacls "$(cygpath -w "$dir/.env.txt")" /inheritance:r > /dev/null
      MSYS_NO_PATHCONV=1 attrib +R "$(cygpath -w "$dir/start-evesynapse.cmd")" ;;
    macOS)
      rm "$plist" "$dir/postgres/pgsql/bin/psql"
      rm -r "$launcher"
      chmod 000 "$dir/.env.txt"
      chmod 755 "$dir/postgres/data" ;;
  esac
}

echo "=== A new install"
run_installer
wait_for_site
has_login_item || fail "There is no login item."
stop_all

echo "=== The login item, with everything stopped"
start_from_login_item
wait_for_site

if [ "$RUNNER_OS" != Linux ]; then
  echo "=== A move to the usual folder"
  key="$(token_key)"
  in_database "CREATE TABLE came_along (n int)"
  echo "mine" > "$old/my notes.txt"
  unset EVESYNAPSE_INSTALL_DIR
  run_installer --move
  dir="$usual"
  wait_for_site
  [ "$(ls -A "$old")" = "my notes.txt" ] || fail "The move left more than the person's own file, or took it along."
  [ "$(token_key)" = "$key" ] || fail "The move lost the token key."
  [ "$(in_database "SELECT count(*) FROM came_along")" = 0 ] || fail "The move lost the database."

  echo "=== The login item after the move, with everything stopped"
  stop_all
  start_from_login_item
  wait_for_site

  echo "=== The Start menu or the app, with everything stopped"
  stop_all
  start_from_launcher
  wait_for_site
fi

echo "=== A repair"
key="$(token_key)"
damage
run_installer --repair
wait_for_site
[ "$(token_key)" = "$key" ] || fail "The repair lost the token key."
grep -q '^EVE_CALLBACK_URL=' "$dir/.env" || fail "The misspelled setting is still misspelled."
has_login_item || fail "The repair did not bring the login item back."
if [ "$RUNNER_OS" != Linux ]; then
  [ -e "$launcher" ] || fail "The repair did not bring the Start menu entry or the app back."
fi

echo "=== Another install over the running one, not starting by itself"
EVESYNAPSE_AUTOSTART=off run_installer
wait_for_site
if has_login_item; then fail "The login item is still there."; fi

echo "=== An uninstall that keeps the data"
echo "mine" > "$dir/my notes.txt"
run_installer --uninstall
if site_answers; then fail "The site still answers."; fi
[ ! -e "$dir/evesynapse$exe" ] || fail "The program is still there."
[ "$(token_key)" = "$key" ] || fail "The settings are gone."
EVESYNAPSE_AUTOSTART=on run_installer
wait_for_site
[ "$(token_key)" = "$key" ] || fail "The new install did not take the old settings."

echo "=== An uninstall that deletes the data"
other="$RUNNER_TEMP/another project"
mkdir -p "$other/postgres/data"
echo "18" > "$other/postgres/data/PG_VERSION"
printf 'EVE_CLIENT_ID=theirs\nDATABASE_URL=postgres://them@localhost/theirs\n' > "$other/.env"
from="$other" run_installer --uninstall --delete-data
[ -f "$other/.env" ] && [ -f "$other/postgres/data/PG_VERSION" ] || fail "It deleted files of another project."
if site_answers; then fail "The site still answers."; fi
if has_login_item; then fail "The login item is still there."; fi
[ "$(ls -A "$dir")" = "my notes.txt" ] || fail "More is left than the person's own file."
if [ "$RUNNER_OS" != Linux ] && [ -e "$launcher" ]; then fail "The Start menu entry or the app is still there."; fi
[ -z "$(ls -A "$from")" ] || fail "The installer left files where it was run."
if [ "$RUNNER_OS" = Linux ]; then
  if id evesynapse > /dev/null 2>&1; then fail "The evesynapse account is still there."; fi
  if [ -e "$unit" ]; then fail "The service is still there."; fi
  if su postgres -c "psql -lqtA" | grep -q '^evesynapse|'; then fail "The database is still there."; fi
fi

if [ "$RUNNER_OS" = Linux ]; then
  echo "=== A database that was here first"
  su postgres -c "psql -qc \"CREATE ROLE evesynapse LOGIN PASSWORD 'theirs'\""
  su postgres -c "createdb -O evesynapse evesynapse"
  run_installer
  wait_for_site
  run_installer --uninstall --delete-data
  su postgres -c "psql -lqtA" | grep -q '^evesynapse|' || fail "It deleted a database it did not make."
fi
echo "Everything passed."
