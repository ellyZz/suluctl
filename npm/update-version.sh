#!/bin/sh
# Point the npm package at a released version: set the version and pin the
# SHA-256 of every archive of that release, from its checksums.txt.
#
#   npm/update-version.sh 0.5.0
set -eu
version=${1:?usage: update-version.sh <version without the v>}
cd "$(dirname "$0")"
curl -fsSL "https://github.com/ellyZz/suluctl/releases/download/v$version/checksums.txt" |
  node -e '
    const lines = require("fs").readFileSync(0, "utf8").trim().split("\n");
    const out = Object.fromEntries(lines.map((l) => l.trim().split(/\s+/).reverse()));
    process.stdout.write(JSON.stringify(out, null, 2) + "\n");
  ' > checksums.json
node -e '
  const fs = require("fs"); const p = JSON.parse(fs.readFileSync("package.json", "utf8"));
  p.version = process.argv[1]; fs.writeFileSync("package.json", JSON.stringify(p, null, 2) + "\n");
' "$version"
echo "npm package now points at v$version ($(grep -c : checksums.json) archives pinned)"
