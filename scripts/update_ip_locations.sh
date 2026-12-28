#!/bin/sh
# Rebuilds the bundled IPv4 location data from one ip2region commit.
# Usage: scripts/update_ip_locations.sh <commit>
set -eu
commit=${1:?usage: update_ip_locations.sh <ip2region commit>}
dir=$(CDPATH= cd -- "$(dirname -- "$0")/../internal/iplocation" && pwd)
base="https://raw.githubusercontent.com/lionsoul2014/ip2region/$commit"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/v4.xdb" "$base/data/ip2region_v4.xdb"
curl -fsSL -o "$tmp/LICENSE" "$base/LICENSE.md"
gzip -9 -n -c "$tmp/v4.xdb" > "$tmp/v4.xdb.gz"
mv -f "$tmp/v4.xdb.gz" "$dir/ip2region_v4.xdb.gz"
mv -f "$tmp/LICENSE" "$dir/LICENSE-ip2region.txt"
printf 'ip2region %s\n' "$commit" > "$dir/SOURCE"
