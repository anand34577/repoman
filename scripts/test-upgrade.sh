#!/usr/bin/env bash
# Installs the last release as a service, fills it, and takes it through upgrade, rollback, backup, restore and
# uninstall. Nothing may get lost on the way.
#
#   sudo scripts/test-upgrade.sh dist/repoman_99.0.0_linux_amd64.tar.gz      (or the macOS archive)
#
# DESTRUCTIVE: for throw-away machines (CI) only. It removes an installed RepoMan with all its data.
set -euo pipefail

[ "${CI:-}" = true ] || { echo "refusing to run outside CI: this deletes the installed RepoMan and its data" >&2; exit 1; }
ARCHIVE=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
HERE=$(cd "$(dirname "$0")" && pwd)
BASE=http://localhost:8081
WORK=$(mktemp -d)
if [ "$(uname)" = Darwin ]; then DATA=/usr/local/var/repoman; else DATA=/var/lib/repoman; fi
step() { printf '\n==> %s\n' "$*"; }
version() { /usr/local/bin/repoman version | awk '{print $2}'; }
put() { curl -sS --fail-with-body -u "admin:$PASS" --upload-file "$WORK/$1" "$BASE/repository/raw-hosted/$1"; }
intact() { for f in "$@"; do curl -sSf "$BASE/repository/raw-hosted/$f" | cmp - "$WORK/$f" || { echo "$f is lost or damaged"; exit 1; }; done; echo "intact: $*"; }

step "install the last release"
sh "$HERE/get.sh" --yes
OLD=$(version)
PASS=$(sed -n 's/.*[Pp]assword[^:]*: *//p' "$DATA/initial-admin-password" | head -1)
[ -n "$PASS" ] || PASS=$(head -1 "$DATA/initial-admin-password")
for f in before after later; do head -c 300000 /dev/urandom >"$WORK/$f"; done
put before

step "upgrade from $OLD"
tar -xzf "$ARCHIVE" -C "$WORK"
INSTALLER=$(ls "$WORK"/repoman_*/install.sh)
sh "$INSTALLER" --yes
NEW=$(version); [ "$NEW" != "$OLD" ]
intact before
put after

step "one backup of the database, made by the installer"
ls "$DATA/backups"
[ "$(find "$DATA/backups" -mindepth 1 -maxdepth 1 -type d | wc -l)" -eq 1 ]

step "roll back to $OLD, then upgrade again"
/usr/local/share/repoman/install.sh --rollback --yes
[ "$(version)" = "$OLD" ]
intact before
sh "$INSTALLER" --yes
intact before
put later

step "backup while the server runs"
RM_DATA_DIR=$DATA /usr/local/bin/repoman backup "$WORK/backup"
RM_DATA_DIR=$DATA /usr/local/bin/repoman backup "$WORK/backup" | tee "$WORK/second"
grep -q ' 0 new files' "$WORK/second"
intact before later

step "lose everything, restore the backup"
sh "$INSTALLER" --uninstall --purge --yes
[ ! -e "$DATA" ]
sh "$INSTALLER" --migrate-from "$WORK/backup" --yes
intact before later
curl -sSf -u "admin:$PASS" -X POST "$BASE/api/tasks/blob-verify/run" >/dev/null; sleep 3
curl -sSf -u "admin:$PASS" "$BASE/api/tasks" | grep -o '"id":"blob-verify"[^}]*' | tee "$WORK/verify"
grep -q 'every uploaded file is intact' "$WORK/verify"

step "uninstall keeps the data"
sh "$INSTALLER" --uninstall --yes
[ -f "$DATA/repoman.db" ]
echo; echo "all steps passed"
