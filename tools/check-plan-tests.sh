#!/usr/bin/env bash
# Check that plan files do not name package-wide, shard-wide or suite-wide test entry points.
# A make devflow test target or a go test command without -run is reported.
# Usage: tools/check-plan-tests.sh <plan-file>...
set -euo pipefail

usage="Usage: tools/check-plan-tests.sh <plan-file>..."

for arg in "$@"; do
  case "$arg" in
    -h | --help)
      printf '%s\n' "$usage"
      exit 0
      ;;
  esac
done

if [ "$#" -eq 0 ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

for file in "$@"; do
  if [ ! -f "$file" ]; then
    printf 'Plan file not found: %s\n' "$file" >&2
    exit 2
  fi
done

awk '
  function clean(t) {
    gsub(/^[^A-Za-z0-9_.\/<>=:-]+/, "", t)
    gsub(/[^A-Za-z0-9_.\/<>=:-]+$/, "", t)
    return t
  }
  function is_target(t) {
    sub(/\.+$/, "", t)
    return t ~ /^check-go-(l1|l2|l3|services|observe|train|ledger|external|scenarios-[A-Za-z0-9_-]+)$/ ||
      t ~ /^check-go-(l2|l3)-[A-Za-z0-9_-]+$/
  }
  function is_run(t) {
    sub(/^[^A-Za-z0-9-]+/, "", t)
    return t ~ /^-run(=|$|[^A-Za-z0-9_-])/
  }
  {
    line = $0
    sub(/\r$/, "", line)
    n = split(line, raw, /[ \t`]+/)
    for (i = 1; i <= n; i++) {
      c[i] = clean(raw[i])
    }

    hit = 0

    for (i = 1; i < n; i++) {
      if (c[i] == "go" && c[i + 1] == "test") {
        has_run = 0
        for (k = i + 2; k <= n; k++) {
          if (is_run(raw[k])) {
            has_run = 1
          }
        }
        if (!has_run) {
          hit = 1
        }
      }
    }

    for (i = 1; i <= n; i++) {
      if (c[i] != "make") {
        continue
      }
      nt = 0
      nr = 0
      j = i + 1
      while (j <= n) {
        t = c[j]
        if (t == "") {
          break
        }
        if (t ~ /^-/) {
          if (is_run(raw[j])) {
            nr++
            rpos[nr] = j
          }
          if (t == "-C" || t == "-f" || t == "-I" || t == "-o" || t == "-W") {
            j += 2
            continue
          }
          j++
          continue
        }
        if (t ~ /^[A-Za-z0-9_.\/<>=:%-]+$/) {
          target = t
          sub(/\.+$/, "", target)
          if (is_target(target)) {
            nt++
            tpos[nt] = j
          }
          j++
          continue
        }
        break
      }
      for (a = 1; a <= nt; a++) {
        exempted = 0
        for (b = 1; b <= nr; b++) {
          if (rpos[b] > tpos[a]) {
            exempted = 1
          }
        }
        if (!exempted) {
          hit = 1
        }
      }
    }

    if (hit) {
      hits++
      printf "line %d: %s\n", FNR, line
    }
  }
  END {
    if (hits > 0) {
      printf "Rewrite each hit to name the tests it runs, for example go test ./internal/train -run '\''^(TestA|TestB)$'\''.\n"
      exit 1
    }
    exit 0
  }
' "$@"
