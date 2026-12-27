#!/bin/sh
# Rebuild jvmup's Mill plugin jar from its source.
#
#   scripts/build-mill-plugin.sh
#
# The Mill exporter loads internal/extract/mill/assets/jvmup-mill.jar into
# the build with --import, to read the repositories each module resolves
# with. The jar is compiled by Mill 1.4.2 from MillRepositories.scala next to
# it, against the libraries of Mill 1.0.6 with that Mill's Scala version:
# Mill keeps plugins binary compatible within 1.x, so it runs on every later
# Mill 1.x (it was checked on 1.0.0, 1.0.6, 1.3.1, 1.4.1 and 1.4.2). The
# coursier of Mill 1.0.0 has no
# CoursierEnv, which the plugin uses to put back the default repositories;
# there that part fails and jvmup falls back unless COURSIER_REPOSITORIES
# is set.
#
# The script also records the SHA-256 of the source and of the jar in
# jvmup-mill.jar.sha256; a unit test, which the release runs too, fails when
# one of them changed without the other.
#
#   scripts/build-mill-plugin.sh --check
#
# rebuilds the jar in a temporary folder and fails unless every entry has
# the same bytes as the committed jar (timestamps aside), so CI shows the
# committed binary is the one its source compiles to.
# Needs mill on PATH and network access to Maven Central.
set -eu

check=false
if [ "${1:-}" = "--check" ]; then
	check=true
fi

root=$(cd "$(dirname "$0")/.." && pwd)
assets="$root/internal/extract/mill/assets"
# A fixed folder: Mill's macros put the source file's absolute path into
# the class files, so a random temporary folder would make every build
# differ (and record the build machine's temp path). macOS reports it as
# /private/tmp; --check ignores that prefix.
work=/tmp/jvmup-mill-plugin-build
rm -rf "$work"
# Without -p: fails when another user of the machine made it meanwhile.
mkdir -m 700 "$work"
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/plugin/src/jvmup"
cp "$assets/MillRepositories.scala" "$work/plugin/src/jvmup/"
cat > "$work/build.mill" <<'EOF'
//| mill-version: 1.4.2
package build
import mill.*, scalalib.*

object plugin extends ScalaModule {
  def scalaVersion = "3.7.3"
  def compileMvnDeps = Seq(mvn"com.lihaoyi::mill-libs:1.0.6")
}
EOF
(cd "$work" && mill --no-daemon --ticker false plugin.jar)
built="$work/out/plugin/jar.dest/out.jar"
if $check; then
	list() { unzip -Z1 "$1" | LC_ALL=C sort; }
	if [ "$(list "$built")" != "$(list "$assets/jvmup-mill.jar")" ]; then
		echo "jvmup-mill.jar: entries differ from a fresh build; run scripts/build-mill-plugin.sh" >&2
		exit 1
	fi
	for entry in $(list "$built"); do
		case "$entry" in */) continue ;; esac
		unzip -p "$built" "$entry" > "$work/a"
		unzip -p "$assets/jvmup-mill.jar" "$entry" > "$work/b"
		if ! cmp -s "$work/a" "$work/b"; then
			case "$entry" in
			*.class)
				# Same code but for the /private prefix of macOS?
				mkdir -p "$work/x/a" "$work/x/b"
				cp "$work/a" "$work/x/a/c.class"
				cp "$work/b" "$work/x/b/c.class"
				javap -c -p -constants "$work/x/a/c.class" | sed -e 's|/private/tmp/|/tmp/|g' -e '/^Compiled from/d' -e "s|$work/x/a/||" > "$work/a.txt"
				javap -c -p -constants "$work/x/b/c.class" | sed -e 's|/private/tmp/|/tmp/|g' -e '/^Compiled from/d' -e "s|$work/x/b/||" > "$work/b.txt"
				if cmp -s "$work/a.txt" "$work/b.txt"; then
					continue
				fi
				echo "javap of a fresh build (<) and of the committed jar (>):" >&2
				diff "$work/a.txt" "$work/b.txt" | head -40 >&2 || true
				;;
			esac
			echo "jvmup-mill.jar: $entry differs from a fresh build; run scripts/build-mill-plugin.sh" >&2
			exit 1
		fi
	done
	echo "jvmup-mill.jar matches its source"
	exit 0
fi
cp "$built" "$assets/jvmup-mill.jar"
sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
(cd "$assets" && sha256 MillRepositories.scala jvmup-mill.jar > jvmup-mill.jar.sha256)
echo "wrote $assets/jvmup-mill.jar"
