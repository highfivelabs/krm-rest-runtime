#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# Runs every fuzz target (func Fuzz*) for a while each, one at a time, as
# go's fuzzer runs only one per invocation.
#
#   hack/fuzz.sh                 every target, 10s each (what hack/ci.sh runs)
#   FUZZTIME=5m hack/fuzz.sh     longer
#   hack/fuzz.sh ./sqlapi        only that package's
#
# A failure writes its input to the package's testdata/fuzz/<target>/:
# commit it with the fix, and `go test` runs it from then on. The seeds each
# target names run in every `go test`, without this script.
set -euo pipefail

cd "$(dirname "$0")/.."
fuzztime=${FUZZTIME:-10s}
pkgs=("$@")
if ((${#pkgs[@]} == 0)); then
  # No mapfile: macOS ships bash 3.2.
  while read -r dir; do pkgs+=("$dir"); done < <(grep -rl --include='*_test.go' --exclude-dir=.worktrees '^func Fuzz' . | xargs -n1 dirname | sort -u)
fi

failures=()
for pkg in "${pkgs[@]}"; do
  while read -r target; do
    [[ $target == Fuzz* ]] || continue
    echo "--- $pkg $target ($fuzztime)"
    go test "$pkg" -run '^$' -fuzz "^${target}\$" -fuzztime "$fuzztime" || failures+=("$pkg $target")
  done < <(go test "$pkg" -list '^Fuzz' | grep '^Fuzz' || true)
done
# Last, so the end of the output (all hack/ci.sh shows of a failed step)
# names what failed.
if ((${#failures[@]})); then
  echo "--- failed: ${failures[*]}"
  exit 1
fi
