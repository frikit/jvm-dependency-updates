scalaVersion := "3.3.1"

libraryDependencies ++= Seq(
  "org.typelevel" %% "cats-effect" % "3.5.0",
  "com.softwaremill.sttp.client3" %% "core" % "3.8.15",
  "org.scalameta" %% "munit" % "1.0.0-M10" % Test
)
