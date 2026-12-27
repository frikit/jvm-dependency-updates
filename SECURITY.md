# Security

## Reporting a vulnerability

Please do not open a public issue. Use GitHub's private vulnerability
reporting for this repository (Security → Report a vulnerability) when it is
enabled, or contact the repository owner directly on GitHub. Include steps
to reproduce and the version (`jvmup version`).

## What jvmup does with your data

* For sbt, Mill, Maven and Gradle it runs your build tool on your build, as
  you would: build files are code. The other builds are read from their files
  without running the tool. A Leiningen build may run `gpg`, to decrypt
  `credentials.clj.gpg`.
* Do not run it on builds you do not trust, whichever tool they use. A build
  file names the repositories and proxies that are asked, and may name what is
  sent to them as a login: the ID of a `settings.xml` server, an environment
  variable or a local file. jvmup follows it as the build tool would. A
  scala-cli configuration that only a file of the project names is not read.
* It asks for version lists (`maven-metadata.xml` or a directory listing) and
  for the POMs of the versions it offers and their parents, only from the repositories your
  build declares, the build tool's default repositories, and the mirrors
  and proxies the build tool would use. The Gradle wrapper's version is
  looked up on `repo.gradle.org`.
* It reads credentials where the build tool reads them (`settings.xml`, sbt
  and coursier credentials, Gradle properties, `~/.netrc` for Bazel, the
  build files), and uses `settings.xml` servers and sbt credentials files
  also for build tools that do not read them, and `JVMUP_REPO_*` environment
  variables; see
  [repositories and credentials](docs/repositories-and-credentials.md#credentials)
  for every source. It sends them only to the matching repository: by host, or
  by the ID the build gives it. For a build tool that does not read
  `settings.xml`, a server's login goes only after the repository asks for it,
  never over plain HTTP to another machine, and only to the origins that the
  settings declare for its ID, if they declare one. jvmup removes URLs and
  userinfo from errors and reports.
* It writes temporary files to the system temp directory and deletes them;
  it does not change your build files. One exception: sbt 2 on Windows, with
  the project and `%TEMP%` on different drives, compiles jvmup's plugin in
  `project\target\jvmup-meta-*`, removed after the run.
