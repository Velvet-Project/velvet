#!/bin/sh
# Go benchmark ratchet for apps/server.
#
# Runs the gated benchmarks once with -benchmem, compares allocs/op and B/op
# with apps/server/perf/go-bench-baseline.json, prints a table, and exits
# non-zero when a metric regresses beyond its tolerance. ns/op is printed for
# information only and never gates.
#
# Usage: scripts/perf/go-bench-check.sh [--update] [--allow-regression] [--input FILE]
#   --update            rewrite the baseline, lowering metrics that improved and
#                       adding new benchmarks. Never raises a metric or drops a
#                       benchmark unless --allow-regression is also given.
#   --allow-regression  report regressions without failing; with --update,
#                       permit raising or dropping baseline entries.
#   --input FILE        parse existing `go test -bench -benchmem` output
#                       instead of running the benchmarks.
#
# Requires: POSIX sh, awk, and Go (unless --input is used).
set -eu

# shellcheck disable=SC1007 # CDPATH= is an intentional empty assignment
repository_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
server_root="$repository_root/apps/server"
baseline="$server_root/perf/go-bench-baseline.json"
module_prefix="github.com/Velvet-Project/velvet-server/"

# Keep this list and pattern in sync with the checked-in baseline.
packages="./internal/storage ./internal/playback ./internal/httpapi"
pattern='^Benchmark(CanonicalSceneListPage|CatalogSearchPage|ResolveClientPolicy|CatalogEntityDirectory|PlaybackSessionCreation|AuthorizationRouteClassification)$'

update=0
allow_regression=0
input=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --update) update=1 ;;
    --allow-regression) allow_regression=1 ;;
    --input)
      [ "$#" -ge 2 ] || { echo "go-bench-check: --input requires a file" >&2; exit 2; }
      input=$2
      shift
      ;;
    -h|--help) sed -n '2,19p' "$0"; exit 0 ;;
    *) echo "go-bench-check: unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT TERM

if [ -n "$input" ]; then
  cp "$input" "$work/raw.txt"
else
  echo "go-bench-check: running benchmarks in apps/server ($packages)" >&2
  # shellcheck disable=SC2086 # packages is an intentional word list
  if ! (cd "$server_root" && go test -run '^$' -bench "$pattern" -benchmem -count=1 $packages) >"$work/raw.txt" 2>&1; then
    cat "$work/raw.txt" >&2
    echo "go-bench-check: benchmark run failed" >&2
    exit 1
  fi
fi

# Normalize to: key allocs bytes ns   (key = package-relative path + "." + name)
awk -v prefix="$module_prefix" '
  /^pkg: / { pkg = $2; sub("^" prefix, "", pkg); next }
  /^Benchmark/ {
    name = $1; sub(/-[0-9]+$/, "", name)
    ns = ""; bytes = ""; allocs = ""
    for (i = 2; i < NF; i++) {
      if ($(i + 1) == "ns/op") ns = $i
      if ($(i + 1) == "B/op") bytes = $i
      if ($(i + 1) == "allocs/op") allocs = $i
    }
    if (allocs == "" || bytes == "") {
      printf "go-bench-check: %s/%s lacks -benchmem metrics\n", pkg, name > "/dev/stderr"
      exit 3
    }
    print pkg "." name, allocs, bytes, ns
  }
' "$work/raw.txt" | sort >"$work/current.txt"

if [ ! -s "$work/current.txt" ]; then
  echo "go-bench-check: no benchmark results were parsed" >&2
  exit 1
fi

allocs_tolerance=2
bytes_tolerance=5
if [ -f "$baseline" ]; then
  # One benchmark per line: "key": {"allocsPerOp": N, "bytesPerOp": N}
  awk '
    /"allocsPerOpPercent"/ { line = $0; gsub(/[^0-9.]/, "", line); print "tolerance allocs " line }
    /"bytesPerOpPercent"/ { line = $0; gsub(/[^0-9.]/, "", line); print "tolerance bytes " line }
    /"allocsPerOp":/ {
      key = $0; sub(/^[ \t]*"/, "", key); sub(/".*$/, "", key)
      allocs = $0; sub(/.*"allocsPerOp":[ \t]*/, "", allocs); sub(/[^0-9.].*$/, "", allocs)
      bytes = $0; sub(/.*"bytesPerOp":[ \t]*/, "", bytes); sub(/[^0-9.].*$/, "", bytes)
      print "bench " key " " allocs " " bytes
    }
  ' "$baseline" >"$work/baseline-raw.txt"
  value=$(awk '$1 == "tolerance" && $2 == "allocs" { print $3 }' "$work/baseline-raw.txt")
  [ -n "$value" ] && allocs_tolerance=$value
  value=$(awk '$1 == "tolerance" && $2 == "bytes" { print $3 }' "$work/baseline-raw.txt")
  [ -n "$value" ] && bytes_tolerance=$value
  awk '$1 == "bench" { print $2, $3, $4 }' "$work/baseline-raw.txt" | sort >"$work/baseline.txt"
else
  echo "go-bench-check: no baseline at ${baseline#"$repository_root"/}; every benchmark is new" >&2
  : >"$work/baseline.txt"
fi

# Compare. Emits the table on stdout and decisions to $work/decisions.txt:
#   keep|lower|raise|add|drop key allocs bytes
awk -v at="$allocs_tolerance" -v bt="$bytes_tolerance" -v decisions="$work/decisions.txt" \
  -v basefile="$work/baseline.txt" '
  function pct(base, cur) {
    if (base == 0) return (cur == 0) ? "0.0%" : "new>0"
    return sprintf("%+.1f%%", (cur - base) * 100 / base)
  }
  function over(base, cur, tolerance) { return cur > base * (1 + tolerance / 100) + 1e-9 }
  BEGIN {
    while ((getline line < basefile) > 0) {
      split(line, field, " ")
      base_allocs[field[1]] = field[2]; base_bytes[field[1]] = field[3]; base_seen[field[1]] = 1
    }
    close(basefile)
  }
  {
    key = $1; cur_allocs = $2; cur_bytes = $3; ns = ($4 == "") ? "-" : $4
    current_seen[key] = 1
    if (!(key in base_seen)) {
      status = "NEW"; regressions++
      printf "%-58s %10s %10s %8s %12s %12s %8s %14s  %s\n", key, "-", cur_allocs, "", "-", cur_bytes, "", ns, status
      print "add", key, cur_allocs, cur_bytes > decisions
      next
    }
    ba = base_allocs[key]; bb = base_bytes[key]
    status = "ok"
    if (over(ba, cur_allocs, at)) status = "REGRESSED allocs/op"
    if (over(bb, cur_bytes, bt)) status = (status == "ok") ? "REGRESSED B/op" : status " + B/op"
    if (status != "ok") regressions++
    else if (cur_allocs + 0 < ba + 0 || cur_bytes + 0 < bb * (1 - bt / 100)) status = "improved"
    printf "%-58s %10s %10s %8s %12s %12s %8s %14s  %s\n", key, ba, cur_allocs, pct(ba, cur_allocs), bb, cur_bytes, pct(bb, cur_bytes), ns, status
    if (status ~ /^REGRESSED/) {
      print "raise", key, cur_allocs, cur_bytes > decisions
    } else {
      new_allocs = (cur_allocs + 0 < ba + 0) ? cur_allocs : ba
      new_bytes = (cur_bytes + 0 < bb + 0) ? cur_bytes : bb
      print ((new_allocs != ba || new_bytes != bb) ? "lower" : "keep"), key, new_allocs, new_bytes, ba, bb > decisions
    }
  }
  END {
    for (key in base_seen) {
      if (!(key in current_seen)) {
        printf "%-58s %10s %10s %8s %12s %12s %8s %14s  %s\n", key, base_allocs[key], "-", "", base_bytes[key], "-", "", "-", "MISSING"
        print "drop", key, base_allocs[key], base_bytes[key] > decisions
        regressions++
      }
    }
    printf "%d\n", regressions > (decisions ".count")
  }
' "$work/current.txt" >"$work/table.txt"
[ -f "$work/decisions.txt" ] || : >"$work/decisions.txt"

printf '%-58s %10s %10s %8s %12s %12s %8s %14s  %s\n' \
  "benchmark" "allocs:base" "allocs:now" "delta" "B/op:base" "B/op:now" "delta" "ns/op(info)" "status"
cat "$work/table.txt"
printf 'tolerance: allocs/op +%s%%, B/op +%s%%; ns/op never gates\n' "$allocs_tolerance" "$bytes_tolerance"
regressions=$(cat "$work/decisions.txt.count")

if [ "$update" -eq 1 ]; then
  if [ "$regressions" -gt 0 ] && [ "$allow_regression" -ne 1 ]; then
    # New benchmarks are not regressions for an update; only raises and drops are.
    blocking=$(awk '$1 == "raise" || $1 == "drop"' "$work/decisions.txt" | wc -l | tr -d ' ')
    if [ "$blocking" -gt 0 ]; then
      echo "go-bench-check: refusing to raise or drop $blocking baseline entr(y/ies) without --allow-regression" >&2
      exit 1
    fi
  fi
  awk -v at="$allocs_tolerance" -v bt="$bytes_tolerance" -v allow="$allow_regression" '
    $1 == "drop" && allow != 1 { keep[$2] = $3 " " $4; next }
    $1 == "drop" { next }
    { keep[$2] = $3 " " $4 }
    END {
      count = 0
      for (key in keep) names[++count] = key
      for (i = 2; i <= count; i++) {
        value = names[i]
        for (j = i - 1; j >= 1 && names[j] > value; j--) names[j + 1] = names[j]
        names[j + 1] = value
      }
      print "{"
      print "  \"schema\": 1,"
      print "  \"description\": \"Go benchmark ratchet for apps/server; maintained by scripts/perf/go-bench-check.sh --update. allocs/op and B/op gate CI; ns/op is informational and not stored.\","
      print "  \"tolerance\": {"
      printf "    \"allocsPerOpPercent\": %s,\n", at
      printf "    \"bytesPerOpPercent\": %s\n", bt
      print "  },"
      print "  \"benchmarks\": {"
      for (i = 1; i <= count; i++) {
        split(keep[names[i]], metrics, " ")
        printf "    \"%s\": {\"allocsPerOp\": %d, \"bytesPerOp\": %d}%s\n", names[i], metrics[1], metrics[2], (i < count) ? "," : ""
      }
      print "  }"
      print "}"
    }
  ' "$work/decisions.txt" >"$work/baseline.json"
  mkdir -p "$(dirname "$baseline")"
  cp "$work/baseline.json" "$baseline"
  echo "go-bench-check: wrote ${baseline#"$repository_root"/}" >&2
  exit 0
fi

if [ "$regressions" -gt 0 ]; then
  if [ "$allow_regression" -eq 1 ]; then
    echo "go-bench-check: $regressions regression(s) allowed by --allow-regression" >&2
    exit 0
  fi
  echo "go-bench-check: $regressions regression(s); fix them or rerun with --update --allow-regression and justify the change" >&2
  exit 1
fi
echo "go-bench-check: all benchmarks within tolerance" >&2
