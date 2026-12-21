#!/usr/bin/env bash
# Submits a crawl run through the search service's POST /api/runs endpoint.
#
# usage: scripts/submit-run.sh <url> [max_depth] [max_links] [scope]
# scope: site (default), section, anywhere, or a URL prefix
# Needs ARACHNE_TOKEN, an API token: make token NAME=<user>.
set -euo pipefail

URL="${1:?usage: submit-run.sh <url> [max_depth] [max_links] [scope]}"
MAX_DEPTH="${2:-2}"
MAX_LINKS="${3:-25}"
SCOPE="${4:-}"

SEARCH_URL="${SEARCH_URL:-http://localhost:8090}"
USE_CACHE="${USE_CACHE:-true}"

if [ -z "${ARACHNE_TOKEN:-}" ]; then
  echo "ARACHNE_TOKEN is not set: run 'make token NAME=<user>' first" >&2
  exit 1
fi

PAYLOAD=$(python3 - "$URL" "$MAX_DEPTH" "$MAX_LINKS" "$USE_CACHE" "$SCOPE" <<'PY'
import json, sys
url, depth, links, use_cache, scope = sys.argv[1:6]
body = {
    "url": url,
    "depth": int(depth),
    "links": int(links),
    "use_cache": use_cache == "true",
}
if scope:
    body["scope"] = scope
print(json.dumps(body))
PY
)

header=$(mktemp)
trap 'rm -f "$header"' EXIT
printf 'Authorization: Bearer %s\n' "$ARACHNE_TOKEN" >"$header"

resp=$(curl -sf -X POST "$SEARCH_URL/api/runs" \
  -H @"$header" \
  -H 'Content-Type: application/json' \
  -d "$PAYLOAD")

run_id=$(python3 -c 'import json, sys; print(json.load(sys.stdin).get("id", ""))' <<<"$resp")
echo "submitted run $run_id  url=$URL depth=$MAX_DEPTH links=$MAX_LINKS${SCOPE:+ scope=$SCOPE}"
