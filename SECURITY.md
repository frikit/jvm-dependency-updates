# Security

## Reporting a vulnerability

Please do not open a public issue. Use GitHub's private vulnerability
reporting for this repository (Security → Report a vulnerability) when it is
enabled, or contact the repository owner directly on GitHub. Include steps
to reproduce and the version (`jvmup version`).

## What jvmup does with your data

* It runs your build tool on your build, as you would. Do not run it on
  builds you do not trust: build files are code.
* It sends `group/artifact` metadata requests only to repositories your build
  declares (and `~/.m2/settings.xml` mirrors).
* It reads credentials from `~/.m2/settings.xml`, `~/.sbt/*credentials*`
  and `JVMUP_REPO_*` environment variables, sends them only to the matching
  repository, and removes URLs and userinfo from errors and reports.
* It writes temporary files to the system temp directory and deletes them;
  it does not change your build files.
