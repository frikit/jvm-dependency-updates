# CI

`jvmup` is a single static binary with no runtime of its own, so a CI job
needs only the binary, a JDK and the project's build tool (or its wrapper).
On runners with Homebrew (GitHub's macOS and Ubuntu images),
`brew install frikit/tap/jvmup` also works; downloading the archive is
faster.

## Choosing the gate

| Goal | Flags | Fails when |
|---|---|---|
| report only | none | never (exit 0) |
| fail on updates | `--fail-on-updates` | something is outdated (exit 1) |
| fail on incomplete checks | `--strict` | a dependency is unchecked or missing, or a repository failed (exit 3) |
| both | `--fail-on-updates --strict` | either (3 when the check is incomplete, else 1) |

Every mode exits 2 on an error: a bad flag, a build that cannot be read.
To tell the cases apart in a script:

```sh
status=0
jvmup --fail-on-updates --strict || status=$?
case $status in
  0) echo "up to date" ;;
  1) echo "updates available" ;;
  3) echo "check incomplete: see the Error lines and the Unchecked and Missing groups" ;;
  *) echo "jvmup failed"; exit "$status" ;;
esac
```

Use `--exclude` for dependencies you deliberately pin, so the gate stays
meaningful.

## GitHub Actions

The recipes below are templates: adapt the setup steps to your build. They
have not been run as-is.

Weekly report as a job summary, plus a failing job when anything is
outdated:

```yaml
name: Dependency updates
on:
  schedule: [{ cron: "0 6 * * 1" }]
  workflow_dispatch:

jobs:
  updates:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-java@v6
        with: { distribution: temurin, java-version: "21" }
      # sbt builds: - uses: sbt/setup-sbt@v1
      - name: Install jvmup
        env:
          VERSION: 0.63.3
        run: |
          base="https://github.com/frikit/jvm-dependency-updates/releases/download/v${VERSION}"
          curl -fsSLO "$base/jvmup_${VERSION}_linux_amd64.tar.gz"
          curl -fsSLO "$base/checksums.txt"
          sha256sum -c checksums.txt --ignore-missing
          tar xzf "jvmup_${VERSION}_linux_amd64.tar.gz"
          echo "$PWD/jvmup_${VERSION}_linux_amd64" >> "$GITHUB_PATH"
      - name: Report
        run: jvmup --format markdown --show-current >> "$GITHUB_STEP_SUMMARY"
      - name: Gate
        run: jvmup --fail-on-updates
```

On a Windows runner (`windows-latest`; from 0.5.0), install the
zip instead. Git Bash has `curl` and `sha256sum`; the zip is unpacked with
Windows' own `tar.exe`, because the runner's Git Bash no longer has
`unzip`:

```yaml
      - name: Install jvmup
        shell: bash
        env:
          VERSION: <version>
        run: |
          name="jvmup_${VERSION}_windows_amd64"
          base="https://github.com/frikit/jvm-dependency-updates/releases/download/v${VERSION}"
          curl -fsSLO "$base/$name.zip"
          curl -fsSLO "$base/checksums.txt"
          sha256sum -c checksums.txt --ignore-missing
          /c/Windows/System32/tar.exe -xf "$name.zip"
          cygpath -w "$PWD/$name" >> "$GITHUB_PATH"
```

Private repositories: pass credentials as environment variables, see
[repositories and credentials](../repositories-and-credentials.md):

```yaml
        env:
          JVMUP_REPO_COMPANY_RELEASES_USERNAME: ${{ secrets.REPO_USER }}
          JVMUP_REPO_COMPANY_RELEASES_PASSWORD: ${{ secrets.REPO_PASSWORD }}
```

### Pull request comment

An untested template, in a workflow of its own:

```yaml
name: Dependency updates of a pull request
on: pull_request

permissions:
  contents: read
  pull-requests: write

jobs:
  updates:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with: { persist-credentials: false }
      # Java, the build tool and "Install jvmup" as above
      - name: Check
        run: jvmup --format markdown > updates.md || true
      - name: Comment on the pull request
        env:
          GH_TOKEN: ${{ github.token }}
          PR: ${{ github.event.pull_request.number }}
        run: gh pr comment "$PR" --repo "$GITHUB_REPOSITORY" --body-file updates.md
```

For sbt, Mill, Maven and Gradle, `jvmup` runs the build of the pull request
(see [SECURITY.md](../../SECURITY.md)), so the step that runs it gets no token,
and the checkout leaves none on disk. A pull request from a fork gets a
read-only token, and the comment fails. Do not use `pull_request_target`
instead: with the pull request's code checked out, the fork's build would run
with a token that can write and with the repository's secrets.

## GitLab CI

An untested template:

```yaml
dependency-updates:
  image: eclipse-temurin:21
  rules:
    - if: $CI_PIPELINE_SOURCE == "schedule"
  script:
    - curl -fsSLO "https://github.com/frikit/jvm-dependency-updates/releases/download/v0.63.3/jvmup_0.63.3_linux_amd64.tar.gz"
    - curl -fsSLO "https://github.com/frikit/jvm-dependency-updates/releases/download/v0.63.3/checksums.txt"
    - sha256sum -c checksums.txt --ignore-missing
    - tar xzf jvmup_0.63.3_linux_amd64.tar.gz && export PATH="$PWD/jvmup_0.63.3_linux_amd64:$PATH"
    - jvmup --format markdown --show-current > updates.md
    - jvmup --fail-on-updates
  artifacts:
    paths: [updates.md]
    when: always
```

## Machine-readable results

Use `--format json` and `jq` to feed dashboards or open tickets; the format
is described in [usage](../usage.md#json).

## Caching

The build tool's own caches (`~/.ivy2`, `~/.cache/coursier`, `~/.m2`,
`~/.gradle`) make the export step faster; `jvmup` itself keeps no cache
between runs.
