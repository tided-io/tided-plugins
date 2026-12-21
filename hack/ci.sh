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

for mod in readers/pdf:tided-reader-pdf readers/xlsx:tided-reader-xlsx readers/docx:tided-reader-docx drivers/cdp:tided-driver-cdp; do
  dir="${mod%:*}"
  bin="${mod#*:}"
  (
    cd "$ROOT/$dir"
    UNFMT="$(gofmt -l .)"
    if [ -n "$UNFMT" ]; then
      echo "FAIL: unformatted Go files in $dir:" >&2
      echo "$UNFMT" >&2
      exit 1
    fi
    go vet ./...
    for pair in darwin:arm64 linux:amd64 windows:amd64; do
      os_name="${pair%:*}"
      arch_name="${pair#*:}"
      GOOS="$os_name" GOARCH="$arch_name" CGO_ENABLED=0 go build -o "$TMP_BUILD/$bin-$os_name-$arch_name" .
      echo "  built $bin ($os_name/$arch_name, CGO_ENABLED=0)"
    done
    go test -race -count=1 ./...
  )
done

echo "==> [ci] 4. Node driver contract tests (drivers/playwright)"
if command -v node >/dev/null 2>&1; then
  node "$ROOT/drivers/playwright/test_driver.mjs"
else
  echo "  note: node not installed; skipped drivers/playwright unit check"
fi

echo "==> [ci] 5. DCO sign-off check"
for sha in $(git rev-list HEAD); do
  if ! git show -s --format=%B "$sha" | grep -q '^Signed-off-by: '; then
    echo "FAIL: commit missing Signed-off-by trailer: $sha" >&2
    exit 1
  fi
done
echo "  all commits carry Signed-off-by trailer"

echo "==> [ci] GREEN"
