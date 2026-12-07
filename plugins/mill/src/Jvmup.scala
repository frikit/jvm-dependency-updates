package io.github.frikit.mill.jvmup

import mill.*
import mill.api.{BuildCtx, Discover, ExternalModule, Result}

trait JvmupModule extends Module {
  def jvmupUpdates(args: String*) = Task.Command(exclusive = true) {
    Jvmup.run(args, Task.env)
  }
}

object Jvmup extends ExternalModule {
  lazy val millDiscover = Discover[this.type]

  def updates(args: String*) = Task.Command(exclusive = true) {
    run(args, Task.env)
  }

  private[jvmup] def run(args: Seq[String], env: Map[String, String]): Result[Unit] = {
    val root = BuildCtx.workspaceRoot
    val bin = sys.props.get("jvmup.binary").orElse(env.get("JVMUP_BIN")).getOrElse("jvmup")
    val code = os.proc(bin, "check", root, args)
      .call(cwd = root, env = env, stdout = os.Inherit, stderr = os.Inherit, check = false).exitCode
    code match {
      case 0 => Result.Success(())
      case 1 => Result.Failure("jvmup: updates available")
      case 3 => Result.Failure("jvmup: check incomplete (exit 3)")
      case n => Result.Failure(s"jvmup failed (exit $n)")
    }
  }
}
