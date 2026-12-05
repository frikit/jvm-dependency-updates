ThisBuild / scalaVersion := "2.13.12"
ThisBuild / crossScalaVersions := Seq("2.13.12", "3.3.1")

lazy val core = project
  .settings(
    libraryDependencies ++= Seq(
      "org.typelevel" %% "cats-core" % "2.9.0",
      "com.google.guava" % "guava" % "32.0.0-jre",
      "org.scalameta" %% "munit" % "0.7.29" % Test
    )
  )

lazy val root = (project in file("."))
  .aggregate(core)
  .dependsOn(core)
  .settings(libraryDependencies += "org.slf4j" % "slf4j-api" % "1.7.36")
