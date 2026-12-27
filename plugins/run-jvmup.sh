#!/bin/sh
# Runs the real jvmup, built from this checkout, from inside a build tool, as
# a user of the plugin or drop-in does: jvmup then starts the same tool on the
# same build. The plugins' own tests use a stand-in for jvmup, so they would
# not see the two runs wait for each other.
# Usage: plugins/run-jvmup.sh sbt|gradle|maven|mill (needs Go, the tool and
# Maven Central; for Maven it installs the plugin into the local repository).
set -eu
tool=$1
cd "$(dirname "$0")/.."
root=$PWD
dir=$(mktemp -d)
# An sbt server that is shutting down may still write to the folder, which makes
# rm fail: try again for a while, and leave the result to the checks.
cleanup() {
  for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
    if rm -rf "$dir" 2>/dev/null; then return; fi
    sleep 1
  done
  echo "could not delete $dir" >&2
}
trap cleanup EXIT
go build -o "$dir/bin/" ./cmd/jvmup
export JVMUP_BIN="$dir/bin/jvmup"
mkdir "$dir/build"
cd "$dir/build"

# check COMMAND...: it must print jvmup's row for the outdated library.
check() {
  "$@" >"$dir/log" 2>&1 || { cat "$dir/log"; echo "failed: $*"; exit 1; }
  grep 'commons-lang3 .*3\.12\.0' "$dir/log" || { cat "$dir/log"; echo "no row for commons-lang3: $*"; exit 1; }
}

case $tool in
  sbt)
    mkdir project
    cp "$root/plugins/sbt/drop-in/JvmupPlugin.scala" project/
    echo 'libraryDependencies += "org.apache.commons" % "commons-lang3" % "3.12.0"' >build.sbt
    for version in 1.13.2 2.1.4; do
      echo "sbt.version=$version" >project/build.properties
      check sbt --batch jvmupUpdates
      sbt --batch shutdown >/dev/null 2>&1 || true # sbt 2 leaves a server
    done
    ;;
  gradle)
    echo "rootProject.name = 'example'" >settings.gradle
    cat >build.gradle <<'BUILD'
plugins { id 'java' }
repositories { mavenCentral() }
dependencies { implementation 'org.apache.commons:commons-lang3:3.12.0' }
BUILD
    check gradle --no-daemon -I "$root/plugins/gradle/drop-in/jvmup.gradle" jvmupUpdates
    ;;
  maven)
    mvn -B -q -f "$root/plugins/maven/pom.xml" install -Dinvoker.skip=true
    cat >pom.xml <<'BUILD'
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId>
  <artifactId>example</artifactId>
  <version>1</version>
  <dependencies>
    <dependency>
      <groupId>org.apache.commons</groupId>
      <artifactId>commons-lang3</artifactId>
      <version>3.12.0</version>
    </dependency>
  </dependencies>
</project>
BUILD
    check mvn -B io.github.frikit:jvmup-maven-plugin:0.1.0-SNAPSHOT:updates
    ;;
  mill)
    cat >build.mill <<'BUILD'
//| mill-version: 1.4.2
package build
import mill.*, javalib.*

object example extends JavaModule {
  def mvnDeps = Seq(mvn"org.apache.commons:commons-lang3:3.12.0")
}
BUILD
    cat "$root/plugins/mill/drop-in/jvmup.mill" >>build.mill
    check mill --no-daemon --no-build-lock jvmupUpdates
    ;;
  *) echo "usage: $0 sbt|gradle|maven|mill" >&2; exit 2 ;;
esac
