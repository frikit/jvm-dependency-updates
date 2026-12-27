#!/bin/sh
# Fail when a package's statement coverage drops below its floor.
#
#   scripts/coverage.sh
#
# Each floor is the coverage measured when it was set, rounded down, less
# two points, so small refactors pass and a package losing its tests does
# not. Raise a floor when a package gains tests; never lower one to make a
# change pass. Packages not listed have no floor. CI runs it in the ubuntu
# unit-test job; the floors hold on Linux and macOS, which run the same
# code (Windows has its own command and colour files, so it is not checked).
set -eu

floors='
cmd/jvmup 95
internal/check 97
internal/edn 96
internal/extract 95
internal/extract/amper 95
internal/extract/ant 97
internal/extract/bazel 96
internal/extract/bld 94
internal/extract/bleep 94
internal/extract/buck2 91
internal/extract/buildfiles 98
internal/extract/clojure 94
internal/extract/gradle 91
internal/extract/jeka 90
internal/extract/leiningen 90
internal/extract/maven 88
internal/extract/mill 95
internal/extract/pants 96
internal/extract/please 90
internal/extract/sbt 86
internal/extract/scalacli 96
internal/extract/scripts 92
internal/metadata 91
internal/model 98
internal/readfile 90
internal/redact 98
internal/report 98
internal/starlark 94
internal/version 97
internal/yamlite 95
'

module=$(go list -m)
status=0
out=$(go test -count=1 -cover ./...) || status=$?
printf '%s\n' "$out"
[ "$status" -eq 0 ] || exit "$status"

printf '%s\n' "$out" | FLOORS=$floors awk -v module="$module/" '
  BEGIN {
    n = split(ENVIRON["FLOORS"], lines, "\n")
    for (i = 1; i <= n; i++) {
      if (split(lines[i], f, " ") == 2) floor[f[1]] = f[2]
    }
  }
  /coverage: [0-9.]+% of statements/ {
    pkg = $2
    sub("^" module, "", pkg)
    match($0, /coverage: [0-9.]+%/)
    pct = substr($0, RSTART + 10, RLENGTH - 11) + 0
    seen[pkg] = 1
    if (pkg in floor && pct < floor[pkg]) {
      printf "%s: coverage %.1f%% is below its floor of %d%%\n", pkg, pct, floor[pkg] > "/dev/stderr"
      failed = 1
    }
  }
  END {
    for (pkg in floor) {
      if (!(pkg in seen)) {
        printf "%s: no coverage reported\n", pkg > "/dev/stderr"
        failed = 1
      }
    }
    exit failed
  }
'
