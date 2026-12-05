enablePlugins(SbtPlugin)

name := "sbt-jvmup"
organization := "io.github.frikit"
version := "0.1.0-SNAPSHOT"
licenses := List(License.Apache2)

scalaVersion := "2.12.18"
crossScalaVersions := Seq("2.12.18", "3.9.0")
pluginCrossBuild / sbtVersion := (scalaBinaryVersion.value match {
  case "2.12" => "1.9.9"
  case "3"    => "2.1.1"
})

scriptedLaunchOpts += "-Dplugin.version=" + version.value
scriptedBufferLog := false
