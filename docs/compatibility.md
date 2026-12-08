# Compatibility

jvmup follows [semantic versioning](https://semver.org/) from 1.0. This page
says what that covers: what a 1.x release keeps working, and what it may
change.

## Stable in 1.x

A 1.x release does not remove or change the meaning of any of these. It may
add to them.

* **Commands**: `jvmup [check]`, `jvmup export`, `jvmup check --model`,
  `jvmup version`, `jvmup help`.
* **Flags** listed by `jvmup --help` and their meaning
  ([usage](usage.md#flags)). Flags may come before or after the directory.
  Their defaults are stable too, except the tuning values `--concurrency`
  and `--timeout`, which may change to suit repositories.
* **Exit codes**: `0` the check ran, `1` updates found with
  `--fail-on-updates`, `2` error, `3` an incomplete check with `--strict`
  ([usage](usage.md#exit-codes)). `2` wins over `3`, `3` over `1`.
* **The JSON report** (`--format json`), version `schemaVersion: 1`
  ([usage](usage.md#json)): its fields, their types, the status values
  `outdated`, `current`, `managed`, `missing`, `unchecked` and the
  `summary` counts of each, and that it lists every result whatever
  `--show-current` says. A new status value would need a new
  `schemaVersion`, so a script may handle these five and nothing else.
* **The model** (`jvmup export`, `check --model`), version
  `schemaVersion: 1` ([the model](integration/model.md)). A 1.x release
  reads every model a 1.0 release reads, and refuses the names 0.7.0
  renamed (`unchecked`, a content rule's `module`) as 1.0 does.
* **Environment variables**: `JVMUP_REPO_<ID>_USERNAME`,
  `JVMUP_REPO_<ID>_PASSWORD` and `JVMUP_BIN`, and the credential sources
  and their order ([repositories and credentials](repositories-and-credentials.md)).
* **Build detection**: a directory jvmup detects as one build tool is not
  detected as another in a later 1.x release; `--tool` names stay valid.
* **Releases**: archives for macOS, Linux and Windows on amd64 and arm64
  with a `checksums.txt` and a build attestation, the Homebrew formula
  `frikit/tap/jvmup`, the Scoop bucket and `go install`
  ([getting started](getting-started.md#1-install)).

## What may change in a minor or patch release

* **New fields** in the JSON report and the model. Consumers must ignore
  fields they do not know; producers of models may leave optional fields
  out.
* **New flags, commands, build tools and credential sources.**
* **Which results a build produces.** jvmup may learn to read more of a
  build (more declarations, more repositories, more credential sources) or
  to leave out rows that are not the build's own. That changes the rows and
  so can change the exit code of `--fail-on-updates` and `--strict`; the
  changelog lists every such change. The repositories themselves change
  all the time, so the same build gives different results from day to day
  anyway: pin a jvmup version in CI if a gate must not move.
* **Version ordering and classification**: a fix to how versions compare,
  or to what counts as a pre-release, is a bug fix
  ([version rules](version-rules.md)). It can change which update is
  offered, and the changelog lists it.
* **The output of `jvmup version`** and `-v`: for people, like text output.
* **Text and Markdown output**: layout, columns, colours, wording and order
  are for people and may change. Parse `--format json` instead.
* **Warning and error messages**: wording may change. In the JSON report,
  `errors` stays a list of strings and `project.warnings` a list of
  strings.
* **Supported build-tool versions**: a minor release may stop supporting
  a build tool version its maintainers no longer support; the changelog
  says so.

## Breaking changes

Anything else that would break a script or a CI job that follows the
documentation is a breaking change. It needs jvmup 2.0, or a new
`schemaVersion` of the report or the model, and the changelog says how to
move.

The build-tool plugins in `plugins/` are not published; their task names
and options follow the same rules on a best-effort basis.

## Before 1.0

Until 1.0, minor versions (0.x) may change any of the above; the
[changelog](../CHANGELOG.md) lists every change.
