#!/usr/bin/env bash
# Runs one part of the end-to-end suite, so CI can run the parts side by side.
#
#   e2e/shard.sh list           names of every test in the suite
#   e2e/shard.sh list 2/4       names of the tests in the second of four parts
#   e2e/shard.sh run 2/4        runs them
#   e2e/shard.sh check 4 DIR    fails unless the logs in DIR (one per part) show
#                               that every test ran, and prints a summary
#
# The list comes from the source, so a new test is always in some part.
# E2E_BIN     a compiled suite (go test -c); without it, go test is used
# E2E_SKIP    tests to skip (go test -skip)
# E2E_LOG     where to write the log (default: only the terminal)
set -euo pipefail
# DIR is given relative to where the script was called from.
if [[ ${1:-} == check && $# -ge 3 ]]; then
  set -- "$1" "$2" "$(cd "$3" && pwd)"
fi
cd "$(dirname "$0")"

# Drive a browser, and have their own jobs.
separate='^(TestMain|TestMattermostUI|TestElementCall|TestWalkthrough|TestWalkthroughMirror)$'

list() {
  local part=${1:-1/1}
  local index=${part%/*} total=${part#*/}
  if ! [[ $part =~ ^[0-9]+/[0-9]+$ ]] || ((index < 1 || index > total)); then
    echo "shard must look like 2/4, got '$part'" >&2
    return 2
  fi
  grep -hoE '^func Test[A-Za-z0-9_]+' ./*_test.go | sed 's/^func //' | grep -vE "$separate" | LC_ALL=C sort |
    awk -v i="$index" -v n="$total" 'NR % n == i % n'
}

run() {
  local names pattern
  names=$(list "$1")
  pattern="^($(paste -sd'|' <<<"$names"))\$"
  echo "Part $1:" $names
  local cmd=(go test -count=1 -v -timeout 60m -run "$pattern" -skip "${E2E_SKIP:-^\$}" .)
  if [[ -n ${E2E_BIN:-} ]]; then
    cmd=("$E2E_BIN" -test.v -test.timeout 60m -test.run "$pattern" -test.skip "${E2E_SKIP:-^\$}")
  fi
  "${cmd[@]}" 2>&1 | tee "${E2E_LOG:-/dev/null}"
}

check() {
  local total=$1 dir=$2 missing=0 passed=0 failed=0 skipped=0 i name result
  local skip=${E2E_SKIP:-}
  echo "| Test | Result |"
  echo "|---|---|"
  for ((i = 1; i <= total; i++)); do
    for name in $(list "$i/$total"); do
      result=$(cat "$dir"/*-"$i".log 2>/dev/null | grep -oE -- "--- (PASS|FAIL|SKIP): $name \([0-9.]+s\)" | head -1 || true)
      case $result in
        *PASS*) passed=$((passed + 1)) ;;
        *FAIL*) failed=$((failed + 1)); echo "| $name | ❌ ${result##* } |" ;;
        *SKIP*) skipped=$((skipped + 1)); echo "| $name | skipped by the test |" ;;
        *)
          if [[ -n $skip && $name =~ ^(${skip%%|^TestCap*})$ ]]; then
            skipped=$((skipped + 1))
            echo "| $name | skipped, see docs/HOMESERVERS.md |"
          else
            missing=$((missing + 1))
            echo "| $name | ❌ did not run |"
          fi
          ;;
      esac
    done
  done
  echo
  echo "$passed passed, $failed failed, $missing did not run, $skipped skipped."
  ((failed == 0 && missing == 0 && passed > 0))
}

case ${1:-} in
  list) list "${2:-1/1}" ;;
  run) run "${2:?which part, such as 1/4}" ;;
  check) check "${2:?number of parts}" "${3:?directory with the logs}" ;;
  *) sed -n '2,16s/^# \{0,1\}//p' "$0"; exit 2 ;;
esac
