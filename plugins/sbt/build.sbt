enablePlugins(SbtPlugin)

name := "sbt-jvmup"
organization := "io.github.frikit"
version := "0.1.0-SNAPSHOT"
licenses := List(License.Apache2)

// The oldest sbt 1 the plugin is built for with its Scala, and sbt 2 with its own.
scalaVersion := "2.12.18"
crossScalaVersions := Seq("2.12.18", "3.9.0")
pluginCrossBuild / sbtVersion := (scalaBinaryVersion.value match {
  case "2.12" => "1.9.9"
  case "3"    => "2.1.4"
})

scriptedLaunchOpts += "-Dplugin.version=" + version.value
scriptedBufferLog := false
