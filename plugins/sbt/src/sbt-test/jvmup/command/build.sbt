lazy val child = project
Global / jvmupBinary := Some((file(".").getCanonicalFile / "run-stub").getPath)
