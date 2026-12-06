# Changelog

All notable changes are listed here. Versions follow
[semantic versioning](https://semver.org/); until 1.0, minor versions may
change behaviour.

## Unreleased

- Documentation: comparison with other update checkers (sbt-updates, Mill,
  Scala Steward, gradle-versions-plugin, versions-maven-plugin, Renovate,
  Dependabot and others), with side-by-side runs and a list of gaps; a
  "Related projects" section in the README.

## 0.2.0 — 2026-12-06

- Install with Homebrew: `brew install frikit/tap/jvmup` (macOS and Linux,
  amd64 and arm64).
- The repository is public.
- Release workflow: release notes come from this changelog, archives include
  the licence, the Homebrew formula is updated automatically and checked
  with `brew install` on macOS and Linux; tags with a hyphen become
  pre-releases.
- `jvmup version` reports the module version for `go install …@vX.Y.Z`
  builds instead of a fixed development string.
- Documentation: getting started, usage, version rules, repositories and
  credentials, troubleshooting, integration guides (plugins, CI, model),
  architecture, contributing, `AGENTS.md`, `llms.txt` and `llms-full.txt`.

## 0.1.0 — 2026-12-05

First release.

- `jvmup check`, `export` and `check --model` for sbt 1.x/2.x, Mill, Maven
  and Gradle (Groovy and Kotlin DSL) builds.
- Lookups only in declared repositories, with credentials
  (`settings.xml`, sbt credentials, environment), mirrors, Ivy-layout sbt
  plugin repositories and directory-listing fallback.
- Version rules: Maven ordering, pre-release and flavour handling, Scala
  binary lines, managed and dynamic versions.
- Text, Markdown and JSON reports; `--fail-on-updates` and `--strict`.
- Plugins (built locally, not published): sbt-jvmup, Gradle plugin
  `io.github.frikit.jvmup`, `jvmup-maven-plugin`, mill-jvmup; plus drop-in
  files.
- Release binaries for macOS and Linux (amd64, arm64).
