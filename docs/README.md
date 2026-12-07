# Documentation

## Using jvmup

* [Getting started](getting-started.md): install, first run, reading the report
* [Usage](usage.md): commands, flags, output formats, exit codes, examples
* [Supported builds](supported-builds.md): what jvmup reads for each build tool, defaults and limits
* [Examples repository](https://github.com/frikit/jvm-dependency-updates-examples): one small project per build tool and language, tested in CI
* [Version rules](version-rules.md): what counts as an update, statuses
* [Repositories and credentials](repositories-and-credentials.md): which repositories are queried, private repositories, mirrors
* [Troubleshooting](troubleshooting.md)
* [Compatibility](compatibility.md): what stays stable across 1.x releases

## Integrating

* [Build-tool plugins](integration/build-tool-plugins.md): `jvmupUpdates` in sbt, Gradle, Maven and Mill
* [CI](integration/ci.md): GitHub Actions, GitLab CI, gates and pull request comments
* [The dependency model](integration/model.md): the JSON contract for other build tools and adapters

## Developing

* [Architecture](architecture.md): pipeline, rules, packages, exporters
* [Comparison](comparison.md): other update checkers, side-by-side runs, what jvmup is missing
* [JVM build tools](jvm-build-tools.md): every JVM build and dependency tool, how each declares dependencies, and candidates for jvmup support
* [Contributing](../CONTRIBUTING.md): setup, tests, adding a build tool, releasing
* [AGENTS.md](../AGENTS.md): concise instructions for coding agents
* [llms.txt](../llms.txt) / [llms-full.txt](../llms-full.txt): documentation index and full text for language models
* [Changelog](../CHANGELOG.md)
