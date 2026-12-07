#!/bin/sh
# Print the Scoop manifest (jvmup.json) for a release.
#
#   scripts/gen-scoop.sh <version> <checksums.txt>
#
# <version> has no leading "v" (0.2.0). <checksums.txt> is the file the
# release workflow attaches to the GitHub release. The manifest installs the
# prebuilt jvmup.exe for Windows, amd64 or arm64. Scoop's autoupdate reads the
# hashes of later releases from their checksums.txt.
set -eu

if [ $# -ne 2 ]; then
  echo "usage: $0 <version> <checksums.txt>" >&2
  exit 2
fi
version=$1
checksums=$2
repo="https://github.com/frikit/jvm-dependency-updates"
base="${repo}/releases/download/v${version}"

sha() {
  file="jvmup_${version}_$1.zip"
  sum=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$checksums")
  if [ -z "$sum" ]; then
    echo "$0: no checksum for $file in $checksums" >&2
    exit 1
  fi
  printf '%s' "$sum"
}

windows_amd64=$(sha windows_amd64)
windows_arm64=$(sha windows_arm64)

cat <<EOF
{
  "version": "${version}",
  "description": "Report available dependency updates for JVM builds",
  "homepage": "${repo}",
  "license": "Apache-2.0",
  "architecture": {
    "64bit": {
      "url": "${base}/jvmup_${version}_windows_amd64.zip",
      "hash": "${windows_amd64}",
      "extract_dir": "jvmup_${version}_windows_amd64"
    },
    "arm64": {
      "url": "${base}/jvmup_${version}_windows_arm64.zip",
      "hash": "${windows_arm64}",
      "extract_dir": "jvmup_${version}_windows_arm64"
    }
  },
  "bin": "jvmup.exe",
  "checkver": {
    "github": "${repo}"
  },
  "autoupdate": {
    "architecture": {
      "64bit": {
        "url": "${repo}/releases/download/v\$version/jvmup_\$version_windows_amd64.zip",
        "extract_dir": "jvmup_\$version_windows_amd64"
      },
      "arm64": {
        "url": "${repo}/releases/download/v\$version/jvmup_\$version_windows_arm64.zip",
        "extract_dir": "jvmup_\$version_windows_arm64"
      }
    },
    "hash": {
      "url": "\$baseurl/checksums.txt"
    }
  }
}
EOF
