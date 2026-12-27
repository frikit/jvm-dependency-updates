#!/bin/sh
set -eu
cd "$(dirname "$0")"
mill publishLocal
mkdir -p out

# One published plugin serves every Mill 1.x: the oldest and the newest one
# that CI tests.
test_consumer() (
version=$1
consumer=$(mktemp -d "$PWD/out/jvmup-test.XXXXXX")
trap 'rm -rf "$consumer"' EXIT
cd "$consumer"
cat > build.mill <<BUILD
//| mill-version: $version
//| mvnDeps: [io.github.frikit::mill-jvmup::0.1.0-SNAPSHOT]
package build
import mill.*
import io.github.frikit.mill.jvmup.JvmupModule
object \`package\` extends JvmupModule
BUILD
# Mill's launcher script takes this before the build's own mill-version.
export MILL_VERSION="$version"
if ! mill --no-daemon --version | grep -Fqx "Mill Build Tool version $version"; then
  echo "mill on PATH does not run Mill $version: put Mill's launcher script there (mill-dist-<version>-mill.sh)" >&2
  exit 1
fi
cat > jvmup <<'STUB'
#!/bin/sh
pwd -P > cwd
printf '%s\n' "$@" > args
echo 'stub stdout'
echo 'stub stderr' >&2
exit "${JVMUP_TEST_EXIT:?}"
STUB
chmod +x jvmup
export PATH="$PWD:$PATH"
unset JVMUP_BIN
for code in 0 1 2 3 17; do
  export JVMUP_TEST_EXIT="$code"
  set -- jvmupUpdates
  case $code in
    1)
      mv jvmup "stub binary"
      export JVMUP_BIN="$PWD/stub binary"
      set -- io.github.frikit.mill.jvmup.Jvmup/updates
      ;;
    2) export JVMUP_BIN="$PWD/missing"; set -- "-Djvmup.binary=$PWD/stub binary" jvmupUpdates ;;
    3 | 17) export JVMUP_BIN="$PWD/stub binary" ;;
  esac
  status=0
  mill --no-daemon "$@" --format 'two words' > log 2>&1 || status=$?
  cat log
  test "$(cat cwd)" = "$(pwd -P)"
  printf '%s\n' check "$(pwd -P)" --format 'two words' | diff - args
  rm cwd args
  grep -F 'stub stdout' log >/dev/null
  grep -F 'stub stderr' log >/dev/null
  case $code in
    0) test "$status" -eq 0 ;;
    1) test "$status" -ne 0 && grep -Fq 'updates available' log ;;
    3) test "$status" -ne 0 && grep -Fq 'jvmup: check incomplete (exit 3)' log ;;
    *) test "$status" -ne 0 && grep -Fq "jvmup failed (exit $code)" log ;;
  esac || exit 1
done

# The real jvmup starts Mill again on this build, while this Mill holds the
# lock on its output folder (#263).
(cd ../../../.. && go build -o "$consumer/real jvmup" ./cmd/jvmup)
export JVMUP_BIN="$PWD/real jvmup"
trap 'mill shutdown; rm -rf "$consumer"' EXIT
for daemon in no yes; do
  set -- jvmupUpdates --show-current
  if [ "$daemon" = no ]; then set -- --no-daemon "$@"; fi
  mill "$@" > log 2>&1 || { cat log; exit 1; }
  cat log
  grep -E "com.lihaoyi:mill +$version " log >/dev/null
done
)

for version in 1.0.6 1.4.2; do
  test_consumer "$version"
done
