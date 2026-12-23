#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")/.."
out="$PWD/dist/coverage"
mkdir -p "$out"

measure() {
  local profile="$out/$1.out"
  go test -race -covermode=atomic -coverprofile="$profile" ./...
  go tool cover -html="$profile" -o "$out/$1.html"
}

measure root
(cd pkg/sdk && measure sdk)

# Each block records a statement count followed by an execution count.
# Weight the total by statements, even across module boundaries.
awk '
  FNR == 1 { if ($0 != "mode: atomic") exit 1; next }
  {
    statements[FILENAME] += $(NF-1)
    if ($NF > 0) covered[FILENAME] += $(NF-1)
  }
  function row(name, hits, count) {
    if (!count) exit 1
    printf "| %s | %d | %d | %.1f%% |\n", name, hits, count, 100*hits/count
  }
  END {
    print "## Go statement coverage\n"
    print "| Module | Covered | Statements | Coverage |"
    print "| --- | ---: | ---: | ---: |"
    for (i=1; i<ARGC; i++) {
      file = ARGV[i]
      row(i == 1 ? "Root" : "SDK", covered[file], statements[file])
      hits += covered[file]
      count += statements[file]
    }
    row("Combined", hits, count)
  }
' "$out/root.out" "$out/sdk.out" > "$out/summary.md"
cat "$out/summary.md"
if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
  cat "$out/summary.md" >> "$GITHUB_STEP_SUMMARY"
fi
