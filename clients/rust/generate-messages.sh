#!/usr/bin/env bash
# Writes src/messages.rs, what the client says to the metrics proxy and reads from it, out of the proxy's own contract, with
# typestry's generator (https://github.com/court-vision/typestry) as it was at one commit, so that a change there comes here
# only when somebody takes it. TYPESTRY=<path> is a checkout of it, for one that isn't there yet.
set -euo pipefail
cd "$(dirname "$0")"

commit=180e90f16523180ccd3d9f7d7ba36aa457a0710b

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

typestry=${TYPESTRY:-}
if [ -z "$typestry" ]; then
  typestry=$work/typestry
  mkdir "$typestry"
  curl -fsSL --retry 3 "https://github.com/court-vision/typestry/archive/$commit.tar.gz" |
    tar -xz --strip-components 1 -C "$typestry"
fi

go run -C ../.. ./cmd/moxie contract > "$work/metrics.json"
PYTHONPATH=$typestry TYPESTRY_HOME=$typestry python3 -m gen types "$work/metrics.json" \
  --only know_metrics take_points --to src/messages.rs
