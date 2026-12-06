#!/bin/sh
# Print the CHANGELOG.md section of one version, without its heading.
#
#   scripts/changelog-section.sh <version> [CHANGELOG.md]
#
# Fails when the section is missing or empty, so a release cannot go out
# without its changelog entry. Headings look like "## 0.2.0 — 2026-12-06".
set -eu

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
  echo "usage: $0 <version> [CHANGELOG.md]" >&2
  exit 2
fi
version=$1
file=${2:-CHANGELOG.md}

section=$(awk -v v="$version" '
  /^## / {
    if (found) exit
    split($0, words, " ")
    if (words[2] == v) { found = 1; next }
  }
  found { print }
' "$file")

if [ -z "$(printf '%s' "$section" | tr -d '[:space:]')" ]; then
  echo "$0: no \"## $version\" section in $file" >&2
  exit 1
fi
printf '%s\n' "$section" | sed -e '/./,$!d'
