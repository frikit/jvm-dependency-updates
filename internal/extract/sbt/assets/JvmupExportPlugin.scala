// Injected by jvmup into the sbt meta-build for one run only. Must compile
// with Scala 2.12 (sbt 1.x) and Scala 3 (sbt 2.x).
package jvmup

import sbt._
import sbt.Keys._
import scala.util.control.NonFatal

object JvmupExportPlugin extends AutoPlugin {
  override def trigger = allRequirements
  override def requires = plugins.JvmPlugin

  override def globalSettings = Seq(
    commands += Command.single("jvmupExport") { (s0: State, out: String) =>
      var s = s0
      val e = Project.extract(s)
      val refs = e.structure.allProjectRefs
      val (cross, warnings) = JvmupCross.builds(e, s, refs)
      val modules = refs.map { ref =>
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
          "repositories" -> JvmupJson.repos(repos),
          "crossBuilds" -> cross.getOrElse(ref, Nil).mkString("[", ",", "]")
        ))
      }
      val json = JvmupJson.obj(Seq(
        "sbtVersion" -> JvmupJson.q(e.get(sbtVersion)),
        "warnings" -> warnings.map(JvmupJson.q).mkString("[", ",", "]"),
        "modules" -> modules.mkString("[", ",", "]"),
        "meta" -> JvmupMeta.json
      ))
      IO.write(file(out), json)
      s
    }
  )
}

// The dependencies of each project at the other entries of its
// crossScalaVersions. Like `++`, each other Scala version re-evaluates the
// settings once, for every project that lists it; nothing is resolved or
// compiled. A project sbt cannot evaluate at a version becomes a warning: its
// main build is exported regardless.
object JvmupCross {
  def builds(e: Extracted, s: State, refs: Seq[ProjectRef]): (Map[ProjectRef, Seq[String]], Seq[String]) = {
    val crossOf: Seq[(ProjectRef, Seq[String])] = refs.map { r =>
      val current = e.getOpt(r / scalaVersion)
      val listed =
        try e.getOpt(r / crossScalaVersions).getOrElse(Nil)
        catch { case NonFatal(_) => Nil }
      r -> listed.map(_.trim).filter(v => v.nonEmpty && !current.contains(v)).distinct
    }
    val versions = crossOf.flatMap(_._2).distinct
    var found = Map.empty[(ProjectRef, String), String]
    var warnings = Vector.empty[String]
    def warn(rs: Seq[ProjectRef], v: String, t: Throwable): Unit = {
      val message = Option(t.getMessage).flatMap(_.linesIterator.map(_.trim).find(_.nonEmpty)).getOrElse(t.getClass.getName)
      warnings :+= rs.map(_.project).mkString(", ") + ": crossScalaVersions entry " + v +
        " could not be evaluated, so only the current scalaVersion is checked: " + message.take(300)
    }
    // Evaluates the projects at Scala version v together; if that fails,
    // each project alone, so one broken project does not hide the others.
    def evaluate(v: String, rs: Seq[ProjectRef]): Unit =
      try {
        val e2 = Project.extract(e.appendWithoutSession(rs.map(r => r / scalaVersion := v), s))
        rs.foreach { r =>
          try {
            val sbv = e2.getOpt(r / scalaBinaryVersion).getOrElse("")
            val deps = e2.getOpt(r / libraryDependencies).getOrElse(Nil).map(m => JvmupJson.module(m, v, sbv))
            found += ((r, v) -> JvmupJson.obj(Seq(
              "scalaVersion" -> JvmupJson.q(v),
              "scalaBinaryVersion" -> JvmupJson.q(sbv),
              "dependencies" -> deps.mkString("[", ",", "]")
            )))
          } catch { case NonFatal(t) => warn(Seq(r), v, t) }
        }
      } catch {
        case NonFatal(t) =>
          if (rs.size > 1) rs.foreach(r => evaluate(v, Seq(r)))
          else warn(rs, v, t)
      }
    versions.foreach(v => evaluate(v, crossOf.collect { case (r, vs) if vs.contains(v) => r }))
    // Each project lists its cross builds in its own crossScalaVersions order.
    val out = crossOf.map { case (r, vs) => r -> vs.flatMap(v => found.get((r, v))) }.toMap
    (out, warnings)
  }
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
