#!/bin/sh
# Single local proof-of-record commit gate for tided-plugins.
set -eu

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

echo "==> [ci] 1. workflow hygiene (no hosted GitHub Actions workflows)"
if [ -d ".github/workflows" ]; then
  echo "FAIL: .github/workflows must not exist; local hack/ci.sh is the gate of record" >&2
  exit 1
fi

echo "==> [ci] 2. private-term scrub and TIDED brand gate (hack/check.sh)"
sh hack/check.sh

echo "==> [ci] 3. Go plugin format, vet, 3-OS CGO_ENABLED=0 build, and -race tests"
TMP_BUILD="$(mktemp -d)"
trap 'rm -rf "$TMP_BUILD"' EXIT

(
  cd "$ROOT/readers/pdf"
  UNFMT="$(gofmt -l .)"
  if [ -n "$UNFMT" ]; then
    echo "FAIL: unformatted Go files in readers/pdf:" >&2
    echo "$UNFMT" >&2
    exit 1
  fi
  go vet ./...
  for pair in darwin:arm64 linux:amd64 windows:amd64; do
    os_name="${pair%:*}"
    arch_name="${pair#*:}"
    GOOS="$os_name" GOARCH="$arch_name" CGO_ENABLED=0 go build -o "$TMP_BUILD/tided-reader-pdf-$os_name-$arch_name" .
    echo "  built tided-reader-pdf ($os_name/$arch_name, CGO_ENABLED=0)"
  done
  go test -race -count=1 ./...
)

echo "==> [ci] 4. DCO sign-off check"
for sha in $(git rev-list HEAD); do
  if ! git show -s --format=%B "$sha" | grep -q '^Signed-off-by: '; then
    echo "FAIL: commit missing Signed-off-by trailer: $sha" >&2
    exit 1
  fi
done
echo "  all commits carry Signed-off-by trailer"

echo "==> [ci] GREEN"
