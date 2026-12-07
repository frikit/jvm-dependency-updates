// Cross-built modules: each lists other Scala versions in crossScalaVersions,
// and some dependencies exist only for some of them.
ThisBuild / scalaVersion := "2.13.12"

lazy val core = project
  .settings(
    crossScalaVersions := Seq("2.13.12", "2.12.18", "3.3.1"),
    libraryDependencies ++= Seq(
      "org.typelevel" %% "cats-core" % "2.9.0",
      "com.google.guava" % "guava" % "32.0.0-jre",
      "org.scalameta" %% "munit" % "0.7.29" % Test
    ),
    libraryDependencies ++= (CrossVersion.partialVersion(scalaVersion.value) match {
      case Some((2, 12)) => Seq("org.scala-lang.modules" %% "scala-collection-compat" % "2.11.0")
      case _             => Nil
    }),
    libraryDependencies ++= (
      if (scalaVersion.value.startsWith("2."))
        Seq(compilerPlugin("org.typelevel" % "kind-projector" % "0.13.2" cross CrossVersion.full))
      else Nil
    )
  )

lazy val app = project
  .dependsOn(core)
  .settings(
    crossScalaVersions := Seq("2.13.12", "3.3.1"),
    libraryDependencies += "io.circe" %% "circe-core" % "0.14.6"
  )

lazy val root = (project in file("."))
  .aggregate(core, app)
  .settings(crossScalaVersions := Nil)
