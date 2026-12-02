#!/usr/bin/env bash

# usage:
# ./run_tests.sh
#
# To use build tags:
#  TESTTAGS="chartdata" ./run_tests.sh
#  TESTTAGS="pgonline" ./run_tests.sh
#  TESTTAGS="pgonline fullpgdb" ./run_tests.sh

set -ex

GV=$(go version | sed "s/^.*go\([0-9.]*\).*/\1/")
echo "Go version: $GV"

TAG_ARGS=()
if [[ -n "${TESTTAGS}" ]]; then
  TAG_ARGS=(-tags "${TESTTAGS}")
fi

# Pinned test data fixtures from https://github.com/dcrlabs/bug-free-happiness
TEST_DATA_COMMIT="f3d8f4c52cb78d205acb0fb5c6cef7f862d91f49"
TEST_DATA_BASE_URL="https://raw.githubusercontent.com/dcrlabs/bug-free-happiness/${TEST_DATA_COMMIT}"
PGSQL_0_199_SHA256="57de9b9c1bb5aca4f002e8497c479159fb53b957f738b1e3e211f998af7dff6c"
TICKET_POOL_SHA256="10c28d1f26cc471dec85c0ea2a3a25222b85f2c4943e9939872bf7fdfeba4f3a"
TICKET_POOL_V1_SHA256="334d991265ee53e97179f77de4428e1aec3d2924e25ea927640b9d0b99b1338f"

verify_sha256() {
  local expected="$1" file="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s  %s\n' "$expected" "$file" | sha256sum -c -
  else
    printf '%s  %s\n' "$expected" "$file" | shasum -a 256 -c -
  fi
}

fetch_and_extract() {
  local relpath="$1" expected_sha256="$2" dest_dir="$3"
  local archive="$TMPDIR/$(basename "$relpath")"
  curl -fsSL "${TEST_DATA_BASE_URL}/${relpath}" -o "$archive"
  verify_sha256 "$expected_sha256" "$archive"
  tar xvf "$archive" -C "$dest_dir"
}

# Check tests
TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT

if [[ $TESTTAGS =~ "pgonline" || $TESTTAGS =~ "chartdata" ]]; then
  mkdir -p ./testutil/dbconfig/test.data
  BLOCK_RANGE="0-199"
  fetch_and_extract "pgdb/pgsql_${BLOCK_RANGE}.tar.xz" "$PGSQL_0_199_SHA256" ./testutil/dbconfig/test.data

  # Set up the tests db.
  psql -U postgres -c "DROP DATABASE IF EXISTS dcrdata_mainnet_test"
  psql -U postgres -c "CREATE DATABASE dcrdata_mainnet_test"

  # Pre-populate the pg db with test data.
  ./testutil/dbload/dbload
fi

fetch_and_extract "stakedb/test_ticket_pool.bdgr.tar.xz" "$TICKET_POOL_SHA256" ./stakedb
fetch_and_extract "stakedb/test_ticket_pool_v1.bdgr.tar.xz" "$TICKET_POOL_V1_SHA256" ./stakedb

# Do the module paths in order so that go mod tidy updates will cascade to
# dependent modules.
MODPATHS="./go.mod ./exchanges/go.mod ./gov/go.mod ./db/dcrpg/go.mod ./cmd/dcrdata/go.mod \
    ./pubsub/democlient/go.mod ./cmd/swapscan-btc/go.mod ./testutil/dbload/go.mod \
    ./testutil/apiload/go.mod ./exchanges/rateserver/go.mod"
#MODPATHS=$(find . -name go.mod -type f -print)

ROOT=$PWD
# run tests on all modules
for MODPATH in $MODPATHS; do
  module=$(dirname "$MODPATH")
  echo "==> ${module}"
  (cd "${module}"
    go test "${TAG_ARGS[@]}" ./...
    golangci-lint run -c ${ROOT}/.golangci.yml
    if [[ "$GV" =~ ^1.27 ]]; then
      MOD_STATUS=$(git status --porcelain go.mod go.sum)
      go mod tidy
      UPDATED_MOD_STATUS=$(git status --porcelain go.mod go.sum)
      if [ "$UPDATED_MOD_STATUS" != "$MOD_STATUS" ]; then
        echo "$module: running 'go mod tidy' modified go.mod and/or go.sum"
      git diff --unified=0 go.mod go.sum
        exit 1
      fi
    fi
  )
done

if [[ $TESTTAGS =~ "pgonline" || $TESTTAGS =~ "chartdata" ]]; then
  # Drop the tests db.
  psql -U postgres -c "DROP DATABASE IF EXISTS dcrdata_mainnet_test"
fi

echo "------------------------------------------"
echo "Tests completed successfully!"

# Remove all the tests data
rm -rf ./stakedb/pooldiffs.bdgr ./stakedb/test_ticket_pool.bdgr ./stakedb/test_ticket_pool_v1.bdgr ./testutil/dbconfig/test.data
