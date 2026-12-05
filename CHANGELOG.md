# Changelog

All notable changes are listed here. Versions follow
[semantic versioning](https://semver.org/); until 1.0, minor versions may
change behaviour.

## Unreleased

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
