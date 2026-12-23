#!/usr/bin/env bash
# check-install.sh <installer>
#
# Installs EveSynapse on this machine the way a person would: into
# a new folder, with every default taken, with the PostgreSQL the
# installer fetches. Passes when the site answers. Then it stops
# everything and installs again over the same folder.
set -euo pipefail

installer="$1"
dir="$RUNNER_TEMP/EveSynapse check" # people's folders have spaces
log="$RUNNER_TEMP/install.log"
plist="$HOME/Library/LaunchAgents/app.evesynapse.plist"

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
  if [ "$RUNNER_OS" = Windows ]; then schtasks //query //tn EveSynapse //v //fo list || true; fi
  echo "The site did not answer within three minutes."
  exit 1
}

stop_all() {
  if [ "$RUNNER_OS" = Windows ]; then
    schtasks //end //tn EveSynapse > /dev/null 2>&1 || true
    taskkill //F //IM evesynapse.exe > /dev/null 2>&1 || true
  else
    launchctl unload "$plist" 2> /dev/null || true
    pkill -x evesynapse || true
  fi
  "$dir/postgres/pgsql/bin/pg_ctl" -D "$dir/postgres/data" -m fast stop
}

mkdir -p "$dir"
echo "=== A new install"
install_app
wait_for_site
stop_all
echo "=== The same folder again"
install_app
wait_for_site
stop_all
