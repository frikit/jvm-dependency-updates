// jvmup adapter for sbt 1.x and 2.x.
//
// Install globally: copy this file to ~/.sbt/1.0/plugins/ (sbt 1.x) or
// ~/.config/sbt/2/plugins/ (sbt 2.x). Or per build: copy it to project/.
// Then run `sbt jvmupUpdates` (extra arguments go to jvmup, for example
// `sbt "jvmupUpdates --format markdown"`).
//
// The command delegates to the native `jvmup` binary on PATH (or the
// JVMUP_BIN environment variable), which reads the build and its plugins
// and checks them. Nothing else is added to the build.
package jvmup.adapter

import sbt._
import sbt.Keys._
import scala.sys.process._

object JvmupAdapterPlugin extends AutoPlugin {
  override def trigger = allRequirements
  override def requires = plugins.JvmPlugin

  override def globalSettings = Seq(
    commands += Command.args("jvmupUpdates", "<jvmup flags>") { (s: State, args: Seq[String]) =>
      val bin = sys.env.getOrElse("JVMUP_BIN", "jvmup")
      val root = Project.extract(s).structure.root.getPath
      val dir = new File(new java.net.URI(Project.extract(s).structure.root.toString))
      val code = Process(bin +: (args :+ dir.getAbsolutePath)).!
      if (code == 0) s
      else if (code == 1) { s.log.warn("jvmup: updates available"); s.fail }
      else if (code == 3) { s.log.error("jvmup: check incomplete (exit 3)"); s.fail }
      else { s.log.error(s"jvmup failed (exit $code)"); s.fail }
    }
  )
}
