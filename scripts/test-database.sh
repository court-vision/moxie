#!/usr/bin/env bash
# Makes an empty database into one the tests can use: the tables as the backend's migrations make them, which is the only
# place they are written, and the role that the service runs as.
#
#   scripts/test-database.sh <a checkout of the backend> <the database's url, as its owner>
set -euo pipefail

backend=$1 url=$2
sql() { psql "$url" -q -v ON_ERROR_STOP=1 "$@"; }

sql -c "CREATE SCHEMA IF NOT EXISTS ops" \
    -c "DO \$\$ BEGIN CREATE ROLE metrics_writer LOGIN PASSWORD 'x'; EXCEPTION WHEN duplicate_object THEN NULL; END \$\$"
found=0
for file in "$backend"/migrations/[0-9]*__metrics*.sql; do
  case $file in *.rollback.sql) continue ;; esac
  [ -e "$file" ] || continue
  sql -1 -f "$file"
  found=1
done
[ "$found" = 1 ] || { echo "no metrics migration in $backend/migrations" >&2; exit 1; }
