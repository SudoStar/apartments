#!/usr/bin/env sh
# Export the top 10 listings of a profile as a PDF from the local database.
# Does not scrape — run `apartments scrape` first if the data is stale.
#
#   scripts/export-top10.sh                 # profile "default"
#   scripts/export-top10.sh family          # another profile
#   scripts/export-top10.sh default -sort market -o ~/top10.pdf
set -eu
cd "$(dirname "$0")/.."
profile="${1:-default}"
[ $# -gt 0 ] && shift
exec go run ./cmd/apartments export -p "$profile" -n 10 "$@"
