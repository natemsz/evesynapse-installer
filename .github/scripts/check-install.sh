#!/usr/bin/env bash
# check-install.sh <installer>
#
# Installs EveSynapse on this machine the way a person would: into
# a new folder, with every default taken, with the PostgreSQL the
# installer fetches. Passes when the site answers. Then it stops
# everything, PostgreSQL too, and expects the site back:
#   - from the login item alone, as after a restart
#   - from a second install over the same folder, with starting at
#     login turned off, which also has to remove the login item
set -euo pipefail

installer="$1"
dir="$RUNNER_TEMP/EveSynapse & 100% check" # people name folders like this
log="$RUNNER_TEMP/install.log"
plist="$HOME/Library/LaunchAgents/app.evesynapse.plist"
run_key='HKCU\Software\Microsoft\Windows\CurrentVersion\Run'

# The runner image sets these for its own PostgreSQL, and Git Bash
# may set USER, which Windows itself does not.
unset PGUSER PGPASSWORD PGDATA PGBIN PGROOT PGHOST PGPORT
if [ "$RUNNER_OS" = Windows ]; then unset USER; fi

export EVESYNAPSE_SOURCE=download
export EVESYNAPSE_EVE_CLIENT_ID= EVESYNAPSE_EVE_CLIENT_SECRET= EVESYNAPSE_ESI_CONTACT=

# show_logs prints what each part said, for a failed run.
show_logs() {
  for f in "$log" "$dir/postgres/pg_ctl.log" "$dir/postgres/postgres.log" "$dir/evesynapse.log"; do
    if [ -f "$f" ]; then echo "--- $f"; tail -n 40 "$f"; fi
  done
}

# install_app runs the installer, and fails when it has not ended
# in ten minutes: a hung install must say so, not time out quietly.
install_app() {
  (cd "$dir" && exec "$installer" > "$log" 2>&1 < /dev/null) &
  local pid=$!
  for _ in $(seq 600); do
    kill -0 "$pid" 2> /dev/null || break
    sleep 1
  done
  if kill -0 "$pid" 2> /dev/null; then
    show_logs
    echo "The installer was still running after ten minutes."
    exit 1
  fi
  if ! wait "$pid"; then
    show_logs
    echo "The installer failed."
    exit 1
  fi
  cat "$log"
}

wait_for_site() {
  for _ in $(seq 90); do
    if curl -fsS -m 5 http://127.0.0.1:8080/healthz 2> /dev/null; then
      echo
      echo "The site answers."
      return
    fi
    sleep 2
  done
  show_logs
  if [ "$RUNNER_OS" = Windows ]; then reg query "$run_key" //v EveSynapse || true; fi
  echo "The site did not answer within three minutes."
  exit 1
}

stop_all() {
  if [ "$RUNNER_OS" = Windows ]; then
    taskkill //F //IM evesynapse.exe > /dev/null 2>&1 || true
  else
    launchctl unload "$plist" 2> /dev/null || true
    pkill -x evesynapse || true
  fi
  "$dir/postgres/pgsql/bin/pg_ctl" -D "$dir/postgres/data" -m fast stop
}

has_login_item() {
  if [ "$RUNNER_OS" = Windows ]; then
    reg query "$run_key" //v EveSynapse > /dev/null 2>&1
  else
    [ -f "$plist" ]
  fi
}

mkdir -p "$dir"
echo "=== A new install"
install_app
wait_for_site
if ! has_login_item; then echo "There is no login item."; exit 1; fi
stop_all

echo "=== The login item, with everything stopped"
if [ "$RUNNER_OS" = Windows ]; then
  # What Windows does with the entry when someone signs in.
  MSYS_NO_PATHCONV=1 powershell -NoProfile -Command "(New-Object -ComObject WScript.Shell).Run((Get-ItemProperty 'HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Run').EveSynapse)"
else
  launchctl load "$plist"
fi
wait_for_site
stop_all

echo "=== The same folder again, not starting at login"
export EVESYNAPSE_AUTOSTART=off
install_app
wait_for_site
if has_login_item; then echo "The login item is still there."; exit 1; fi
stop_all
