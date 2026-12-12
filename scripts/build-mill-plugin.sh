#!/bin/sh
# Rebuild jvmup's Mill plugin jar from its source.
#
#   scripts/build-mill-plugin.sh
#
# The Mill exporter loads internal/extract/mill/assets/jvmup-mill.jar into
# the build with --import, to read the repositories each module resolves
# with. The jar is compiled from MillRepositories.scala next to it, against
# Mill 1.0.6 with that Mill's Scala version: Mill keeps plugins binary
# compatible within 1.x, so it runs on every later Mill 1.x (it was checked
# on 1.0.0, 1.0.6, 1.3.1 and 1.4.1). The coursier of Mill 1.0.0 has no
# CoursierEnv, which the plugin uses to put back the default repositories;
# there that part fails and jvmup falls back unless COURSIER_REPOSITORIES
# is set.
#
# The script also records the source's SHA-256 in jvmup-mill.jar.sha256; a
# unit test fails when the source changed and the jar was not rebuilt.
# Needs mill on PATH and network access to Maven Central.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
assets="$root/internal/extract/mill/assets"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/plugin/src/jvmup"
cp "$assets/MillRepositories.scala" "$work/plugin/src/jvmup/"
cat > "$work/build.mill" <<'EOF'
//| mill-version: 1.4.1
package build
import mill.*, scalalib.*

object plugin extends ScalaModule {
  def scalaVersion = "3.7.3"
  def compileMvnDeps = Seq(mvn"com.lihaoyi::mill-libs:1.0.6")
}
EOF
(cd "$work" && mill --no-daemon --ticker false plugin.jar)
cp "$work/out/plugin/jar.dest/out.jar" "$assets/jvmup-mill.jar"
if command -v sha256sum >/dev/null 2>&1; then
	sum=$(sha256sum "$assets/MillRepositories.scala")
else
	sum=$(shasum -a 256 "$assets/MillRepositories.scala")
fi
echo "${sum%% *}" > "$assets/jvmup-mill.jar.sha256"
echo "wrote $assets/jvmup-mill.jar"
