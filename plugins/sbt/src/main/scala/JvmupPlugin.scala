package io.github.frikit.sbt.jvmup

import sbt._
import sbt.Keys._
import scala.sys.process.Process

object JvmupPlugin extends AutoPlugin {
  override def requires = plugins.JvmPlugin
  override def trigger = allRequirements

  object autoImport {
    val jvmupBinary = settingKey[Option[String]]("Executable used by jvmupUpdates.")
  }
  import autoImport._

  override def globalSettings = Seq(
    jvmupBinary := None,
    commands += Command.args("jvmupUpdates", "<jvmup flags>") { (state, args) =>
      val build = Project.extract(state)
      val root = new File(build.structure.root)
      val binary = build.get(jvmupBinary).orElse(sys.env.get("JVMUP_BIN")).getOrElse("jvmup")
      val command = Seq(binary, "check", root.getAbsolutePath) ++ args
      Process(command, root).! match {
        case 0 => state
        case 1 =>
          state.log.error("jvmup: updates available")
          state.fail
        case 3 =>
          state.log.error("jvmup: check incomplete (exit 3)")
          state.fail
        case n =>
          state.log.error(s"jvmup failed (exit $n)")
          state.fail
      }
    }
  )
}
