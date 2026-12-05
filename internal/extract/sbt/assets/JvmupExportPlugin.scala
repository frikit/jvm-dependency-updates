// Injected by jvmup into the sbt meta-build for one run only. Must compile
// with Scala 2.12 (sbt 1.x) and Scala 3 (sbt 2.x).
package jvmup

import sbt._
import sbt.Keys._

object JvmupExportPlugin extends AutoPlugin {
  override def trigger = allRequirements
  override def requires = plugins.JvmPlugin

  override def globalSettings = Seq(
    commands += Command.single("jvmupExport") { (s0: State, out: String) =>
      var s = s0
      val e = Project.extract(s)
      val modules = e.structure.allProjectRefs.map { ref =>
        def opt[T](k: SettingKey[T]): Option[T] = e.getOpt(ref / k)
        val sv = opt(scalaVersion).getOrElse("")
        val sbv = opt(scalaBinaryVersion).getOrElse("")
        val deps = opt(libraryDependencies).getOrElse(Nil).map(m => JvmupJson.module(m, sv, sbv))
        val repos: Seq[Resolver] =
          try {
            val (s1, rs) = e.runTask(ref / externalResolvers, s)
            s = s1
            rs
          } catch { case _: Throwable => opt(resolvers).getOrElse(Nil) }
        JvmupJson.obj(Seq(
          "name" -> JvmupJson.q(ref.project),
          "scalaVersion" -> JvmupJson.q(sv),
          "scalaBinaryVersion" -> JvmupJson.q(sbv),
          "dependencies" -> deps.mkString("[", ",", "]"),
          "repositories" -> JvmupJson.repos(repos)
        ))
      }
      val json = JvmupJson.obj(Seq(
        "sbtVersion" -> JvmupJson.q(e.get(sbtVersion)),
        "modules" -> modules.mkString("[", ",", "]"),
        "meta" -> JvmupMeta.json
      ))
      IO.write(file(out), json)
      s
    }
  )
}

object JvmupJson {
  def q(s: String): String = {
    val b = new java.lang.StringBuilder("\"")
    s.foreach {
      case '"'           => b.append("\\\"")
      case '\\'          => b.append("\\\\")
      case c if c < ' '  => b.append("\\u%04x".format(c.toInt))
      case c             => b.append(c)
    }
    b.append('"').toString
  }

  def obj(fields: Seq[(String, String)]): String = fields.map { case (k, v) => q(k) + ":" + v }.mkString("{", ",", "}")

  def crossName(c: CrossVersion): String = c.getClass.getSimpleName.stripSuffix("$").toLowerCase

  def module(m: ModuleID, sv: String, sbv: String): String = {
    val physical =
      try CrossVersion(m.crossVersion, sv, sbv).map(f => f(m.name)).getOrElse(m.name)
      catch { case _: Throwable => m.name }
    obj(Seq(
      "group" -> q(m.organization),
      "name" -> q(m.name),
      "artifact" -> q(physical),
      "version" -> q(m.revision),
      "crossVersion" -> q(crossName(m.crossVersion)),
      "scope" -> q(m.configurations.getOrElse("")),
      "attributes" -> obj(m.extraAttributes.toSeq.map { case (k, v) => (k, q(v)) })
    ))
  }

  // Maven repositories, plus Ivy repositories that use sbt's ivyStylePatterns
  // (where most sbt 1 plugins outside Maven Central live).
  val IvyStyle = "[organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)"

  def repos(rs: Seq[Resolver]): String =
    rs.flatMap {
      case r: MavenRepository => Seq(obj(Seq("id" -> q(r.name), "url" -> q(r.root))))
      case r: URLRepository =>
        r.patterns.ivyPatterns.headOption.toSeq.flatMap { p =>
          val i = if (p.contains(IvyStyle)) p.indexOf("[organisation]") else -1
          if (i > 0 && !r.patterns.isMavenCompatible)
            Seq(obj(Seq("id" -> q(r.name), "url" -> q(p.substring(0, i)), "layout" -> q("ivy"))))
          else Nil
        }
      case _ => Nil
    }.mkString("[", ",", "]")
}
