#!/usr/bin/env bash
# The function test hook has the shape the platform runs, asks the three
# services inside the cluster, and is absent when nothing is bound.
# CI calls this as: bash function-test-render.sh <chart folder>
set -euo pipefail
CHART_DIR="$(cd "${1:-$(dirname "$0")/..}" && pwd)"
CHECK="$(cd "$CHART_DIR/../../.." && pwd)/scripts/check-function-test.py"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# The chart needs its library; a lock written here is removed again.
if ! ls "$CHART_DIR"/charts/secrets-lib-*.tgz >/dev/null 2>&1; then
  had_lock=0; [ ! -e "$CHART_DIR/Chart.lock" ] || had_lock=1
  helm dependency build "$CHART_DIR" >/dev/null
  [ "$had_lock" = 1 ] || rm -f "$CHART_DIR/Chart.lock"
fi

helm template cards "$CHART_DIR" -f "$CHART_DIR/ci/render-values.yaml" > "$TMP/bound.yaml"
python3 "$CHECK" --chart bp-vcard --release cards < "$TMP/bound.yaml"

helm template cards "$CHART_DIR" > "$TMP/default.yaml"
python3 "$CHECK" --chart bp-vcard --release cards --absent < "$TMP/default.yaml"

# The arguments the image's self-test takes; the last two end in a space.
IN=default.svc.cluster.local:8080
want="self-test|--api=http://cards-api.$IN|--photos=http://cards-photos.$IN|--web=http://cards-web.$IN"
want="$want|--pass-line=FUNCTION-TEST pass bp-vcard |--fail-line=FUNCTION-TEST fail bp-vcard "
found=$(yq ea 'select(.kind == "Pod") | .spec.containers[0].args | join("|")' "$TMP/bound.yaml")
[ "$found" = "$want" ] || { echo "FAIL the arguments: expected '$want', found '$found'"; exit 1; }
echo "PASS the self-test asks the API, the photos and the page inside the cluster"

# It uses the public surface alone: no mounted value, no token.
found=$(yq ea 'select(.kind == "Pod") | [(.spec.volumes // [])[] | select(has("emptyDir") | not)] | length' "$TMP/bound.yaml")
[ "$found" = 0 ] || { echo "FAIL the function test mounts $found volumes that are not empty"; exit 1; }
echo "PASS the self-test holds no secret"
