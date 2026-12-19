#!/bin/sh
# Build suluctl with the Sulu web interface inside it, so `suluctl up` needs no --frontend.
#
#   scripts/build-with-frontend.sh <dir of a built Sulu frontend> [output binary]
#
# The frontend is copied to internal/server/webdist (git-ignored) and compiled
# in with the "frontend" build tag. It is not part of this repository and has
# its own license: only build and distribute such a binary if you may.
set -eu

dist=${1:?usage: build-with-frontend.sh <frontend dist dir> [output binary]}
out=${2:-suluctl}
root=$(cd "$(dirname "$0")/.." && pwd)

[ -f "$dist/index.html" ] || { echo "$dist has no index.html: not a built frontend" >&2; exit 2; }

rm -rf "$root/internal/server/webdist"
mkdir -p "$root/internal/server/webdist"
cp -R "$dist"/. "$root/internal/server/webdist/"

cd "$root"
CGO_ENABLED=0 go build -tags frontend -ldflags "-s -w" -o "$out" .
echo "built $out with the web interface from $dist"
