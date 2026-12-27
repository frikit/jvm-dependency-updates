// Injected by jvmup into the sbt meta-build for one run only. Must compile
// with Scala 2.12 (sbt 1.x) and Scala 3 (sbt 2.x).
package jvmup

import sbt._
import sbt.Keys._
import scala.util.control.NonFatal

object JvmupExportPlugin extends AutoPlugin {
  override def trigger = allRequirements
  // CorePlugin, not JvmPlugin: a build whose projects all disable
  // JvmPlugin still gets jvmupMeta, so that its own meta-build is exported
  // and not that of a build it refers to.
  override def requires = plugins.CorePlugin

  // The meta-build of every build in the run (a ProjectRef to another build
  // brings that build's) compiles its own JvmupMeta, and the command may come
  // from any of them: each build keeps its own JSON in this setting, and the
  // command reads the root build's.
  val jvmupMeta = SettingKey[String]("jvmupMeta", "The meta-build of this build, as JSON, for jvmupExport.")

  // JvmupMeta and JvmupPlay are compiled into each meta-build, so the
  // constants come from this build's own plugins.
  override def buildSettings = Seq(jvmupMeta := JvmupPlay.withConstants(JvmupMeta.json))

  override def globalSettings = Seq(
    commands += Command.single("jvmupExport") { (s0: State, out: String) =>
      var s = s0
      val e = Project.extract(s)
      val refs = e.structure.allProjectRefs
      val (cross, warnings) = JvmupCross.builds(e, s, refs)
      // useCoursier (sbt 1.3 to 1.x), looked up by name: sbt 2 has no Ivy.
      val useCoursierKey = e.structure.index.keyMap.get("useCoursier").map(k => SettingKey(k.asInstanceOf[AttributeKey[Boolean]]))
      // sbt-twirl's twirlVersion, the version of the twirl-api it adds.
      val twirlVersionKey = e.structure.index.keyMap.get("twirlVersion").map(k => SettingKey(k.asInstanceOf[AttributeKey[Any]]))
      val modules = refs.map { ref =>
        def opt[T](k: SettingKey[T]): Option[T] = e.getOpt(ref / k)
        val sv = opt(scalaVersion).getOrElse("")
        val sbv = opt(scalaBinaryVersion).getOrElse("")
        val deps = opt(libraryDependencies).getOrElse(Nil).map(m => JvmupJson.module(m, sv, sbv))
        // sbt resolves with fullResolvers (coursierResolvers and Ivy take
        // them, less the inter-project resolver, which JvmupJson.repos
        // leaves out): with sbt.override.build.repos=true the repositories
        // file (~/.sbt/repositories) replaces the build's, and a build may
        // add to them. Where that task fails, as sbt defines it.
        val repos: Seq[Resolver] =
          try {
            val (s1, rs) = e.runTask(ref / fullResolvers, s)
            s = s1
            rs
          } catch {
            case _: Throwable =>
              (if (opt(overrideBuildResolvers).getOrElse(false))
                try {
                  val (s1, rs) = e.runTask(ref / bootResolvers, s)
                  s = s1
                  rs
                } catch { case _: Throwable => None }
              else None).getOrElse {
                try {
                  val (s1, rs) = e.runTask(ref / externalResolvers, s)
                  s = s1
                  rs
                } catch { case _: Throwable => opt(resolvers).getOrElse(Nil) }
              }
          }
        JvmupJson.obj(Seq(
          "name" -> JvmupJson.q(ref.project),
          "scalaVersion" -> JvmupJson.q(sv),
          "scalaBinaryVersion" -> JvmupJson.q(sbv),
          "dependencies" -> deps.mkString("[", ",", "]"),
          "overrides" -> JvmupJson.overrides(opt(dependencyOverrides).getOrElse(Nil), sv, sbv),
          "repositories" -> JvmupJson.repos(repos),
          "unsearched" -> JvmupJson.unsearched(repos),
          "crossBuilds" -> cross.getOrElse(ref, Nil).mkString("[", ",", "]"),
          "useCoursier" -> (try useCoursierKey.flatMap(k => opt(k)).fold("null")(_.toString) catch { case NonFatal(_) => "null" }),
          // The root project of the build jvmup runs in: sbt-scalafmt
          // downloads scalafmt from its resolvers.
          "root" -> (try { ref.build == e.structure.root && ref.project == e.structure.rootProject(ref.build) } catch { case NonFatal(_) => false }).toString,
          // Tells apart projects of the same name in different builds.
          "build" -> JvmupJson.q(ref.build.toString),
          // sbt also loads the .sbt files of this folder for the project.
          "base" -> JvmupJson.q(try opt(baseDirectory).fold("")(_.getAbsolutePath) catch { case NonFatal(_) => "" }),
          // The project's AutoPlugins of Play and Twirl, which add
          // dependencies of their own (play-server, twirl-api, ...).
          "playPlugins" -> (try e.structure.units.get(ref.build).flatMap(_.defined.get(ref.project)).toSeq
            .flatMap(_.autoPlugins.map(_.label)).filter(_.startsWith("play.")).distinct.sorted.map(JvmupJson.q)
            catch { case NonFatal(_) => Nil }).mkString("[", ",", "]"),
          "twirlVersion" -> JvmupJson.q(try twirlVersionKey.flatMap(k => opt(k)).fold("")(_.toString) catch { case NonFatal(_) => "" })
        ))
      }
      // The other builds (ProjectRef): each has a meta-build, whose
      // constants are read as that build loads them, and its own sources.
      val builds = e.structure.units.keys.toSeq.filter(_ != e.structure.root).sortBy(_.toString).map { uri =>
        JvmupJson.obj(Seq(
          "uri" -> JvmupJson.q(uri.toString),
          "base" -> JvmupJson.q(try e.structure.units(uri).localBase.getAbsolutePath catch { case NonFatal(_) => "" }),
          "meta" -> JvmupExportPlugin.metaOf(e, uri).getOrElse("{}")
        ))
      }
      val meta = JvmupExportPlugin.rootMeta(e)
      val metaWarnings =
        if (meta.isEmpty) Seq("the meta-build of the root build (project/) could not be read, so its plugins are not checked")
        else Nil
      val json = JvmupJson.obj(Seq(
        "sbtVersion" -> JvmupJson.q(e.get(sbtVersion)),
        "warnings" -> (warnings ++ metaWarnings).map(JvmupJson.q).mkString("[", ",", "]"),
        "modules" -> modules.mkString("[", ",", "]"),
        "meta" -> meta.getOrElse("{}"),
        "metaMissing" -> meta.isEmpty.toString,
        "builds" -> builds.mkString("[", ",", "]")
      ))
      IO.write(file(out), json)
      s = JvmupCredentials.write(e, s, refs, new File(file(out).getParentFile, "credentials.json"))
      s = JvmupCredentials.writeProjects(e, s, refs, new File(file(out).getParentFile, "project-credentials.json"))
      JvmupProxy.write(new File(file(out).getParentFile, "proxy.json"))
      s
    }
  )

  // The root build's meta-build, from its jvmupMeta, looked up by name: the
  // key of another build's plugin is another instance. None when the root
  // build has none: this plugin's own JvmupMeta may be another build's.
  def rootMeta(e: Extracted): Option[String] = metaOf(e, e.structure.root)

  // The meta-build of the build uri, the same way.
  def metaOf(e: Extracted, uri: URI): Option[String] =
    try e.structure.index.keyMap.get("jvmupMeta").flatMap { k =>
      (BuildRef(uri) / SettingKey(k.asInstanceOf[AttributeKey[String]])).get(e.structure.data)
    }
    catch { case NonFatal(_) => None }
}

// The version constants of Play's sbt plugin (play.core.PlayVersion:
// current, pekkoVersion, akkaVersion, ...), read by reflection from the
// meta-build whose classes load this object, where the build definition
// finds them too. jvmup marks a dependency whose version equals one, when
// the build's sources name it, as managed by the plugin. None without Play.
object JvmupPlay {
  def constants(loader: ClassLoader): Seq[(String, String)] =
    try {
      val c = Class.forName("play.core.PlayVersion$", true, loader)
      val module = c.getField("MODULE$").get(null)
      c.getMethods.toSeq
        .filter(m => m.getDeclaringClass == c && m.getParameterCount == 0 && m.getReturnType == classOf[String] && m.getName != "toString")
        .sortBy(_.getName)
        .flatMap(m => Option(m.invoke(module)).map(v => m.getName -> v.toString))
    } catch { case _: Throwable => Nil }

  // The modules of Play's components (play.sbt.PlayImport: guice, ws,
  // filters, ...), "group:name", from the fields of its vals only: some
  // defs throw. Scala 3 makes them static.
  def components(loader: ClassLoader): Seq[String] =
    try {
      val c = Class.forName("play.sbt.PlayImport$", true, loader)
      val module = c.getField("MODULE$").get(null)
      c.getDeclaredFields.toSeq
        .filter(f => classOf[ModuleID].isAssignableFrom(f.getType))
        .flatMap { f =>
          try {
            f.setAccessible(true)
            f.get(module) match {
              case m: ModuleID => Seq(m.organization + ":" + m.name)
              case _ => Nil
            }
          } catch { case _: Throwable => Nil }
        }
        .distinct.sorted
    } catch { case _: Throwable => Nil }

  // The twirl-api version sbt-twirl sets by default, read as it reads it.
  def twirlVersion(loader: ClassLoader): Option[String] =
    try {
      val in = loader.getResourceAsStream("twirl.version.properties")
      if (in == null) None
      else
        try {
          val props = new java.util.Properties
          props.load(in)
          Option(props.getProperty("twirl.api.version")).map(_.trim).filter(_.nonEmpty)
        } finally in.close()
    } catch { case _: Throwable => None }

  // json with fields for the constants (playVersion), the components
  // (playComponents) and sbt-twirl's default version (twirlVersion), when
  // the meta-build has them.
  def withConstants(json: String): String = {
    val loader = getClass.getClassLoader
    val cs = constants(loader)
    val fields =
      (if (cs.isEmpty) Nil
       else Seq(
         "playVersion" -> JvmupJson.obj(cs.map { case (k, v) => (k, JvmupJson.q(v)) }),
         "playComponents" -> components(loader).map(JvmupJson.q).mkString("[", ",", "]")
       )) ++ twirlVersion(loader).map(v => "twirlVersion" -> JvmupJson.q(v)).toSeq
    if (fields.isEmpty || !json.startsWith("{") || !json.endsWith("}")) json
    else json.stripSuffix("}") + (if (json == "{}") "" else ",") + fields.map { case (k, v) => JvmupJson.q(k) + ":" + v }.mkString(",") + "}"
  }
}

// The repository credentials sbt resolved, written to a file jvmup created
// for them; never into the model. allCredentials (sbt 1.3 and later) is what
// the update task sends: the credentials of ThisBuild, the root project and
// each project, SBT_CREDENTIALS included, with credentials files loaded (a
// missing or unreadable one is skipped with sbt's warning). sbt keeps them in
// one registry per process, so they include the meta-build's. Nothing here
// fails the export.
object JvmupCredentials {
  def write(e: Extracted, s0: State, refs: Seq[ProjectRef], file: File): State = {
    var s = s0
    if (!file.isFile) return s
    try {
      // Looked up by name, so the plugin also compiles where sbt has no such key.
      val allCredentials = TaskKey(e.structure.index.keyMap("allCredentials").asInstanceOf[AttributeKey[Task[Seq[AnyRef]]]])
      val entries = new scala.collection.mutable.LinkedHashSet[String]
      refs.foreach { ref =>
        try {
          val (s1, cs) = e.runTask(ref / allCredentials, s)
          s = s1
          cs.foreach(c => direct(c).foreach(entries += _))
        } catch { case NonFatal(_) => }
      }
      // The file exists and only its owner can read it; it is not recreated.
      java.nio.file.Files.write(file.toPath, entries.mkString("[", ",", "]").getBytes("UTF-8"))
    } catch { case NonFatal(_) => }
    s
  }

  // Each project's own credentials, in order, as sbt-scalafmt before 2.6
  // hands them to scalafmt-dynamic: credentials files loaded, an unreadable
  // one skipped (sbt-scalafmt's CredentialsUtils.toDirect in a Try).
  def writeProjects(e: Extracted, s0: State, refs: Seq[ProjectRef], file: File): State = {
    var s = s0
    if (!file.isFile) return s
    try {
      val entries = refs.map { ref =>
        val cs = try {
          val (s1, cs) = e.runTask(ref / credentials, s)
          s = s1
          cs.flatMap(c => toDirect(c).flatMap(direct))
        } catch { case NonFatal(_) => Nil }
        JvmupJson.obj(Seq(
          "build" -> JvmupJson.q(ref.build.toString),
          "project" -> JvmupJson.q(ref.project),
          "credentials" -> cs.mkString("[", ",", "]")
        ))
      }
      java.nio.file.Files.write(file.toPath, entries.mkString("[", ",", "]").getBytes("UTF-8"))
    } catch { case NonFatal(_) => }
    s
  }

  // Credentials.toDirect of sbt 1, IvyCredentials.toDirect of sbt 2,
  // looked up by name so that the plugin compiles for both.
  private lazy val toDirectMethod: Option[(AnyRef, java.lang.reflect.Method)] =
    Seq("sbt.librarymanagement.ivy.Credentials$", "sbt.internal.librarymanagement.ivy.IvyCredentials$").iterator.flatMap { name =>
      try {
        val c = Class.forName(name, true, getClass.getClassLoader)
        c.getMethods.find(m => m.getName == "toDirect" && m.getParameterCount == 1).map(m => (c.getField("MODULE$").get(null), m))
      } catch { case NonFatal(_) => None }
    }.toSeq.headOption

  private def toDirect(c: AnyRef): Option[AnyRef] =
    toDirectMethod.flatMap { case (o, m) =>
      try Option(m.invoke(o, c)) catch { case NonFatal(_) => None }
    }

  // sbt 1 and sbt 2 have different DirectCredentials classes with the same
  // accessors. allCredentials holds only direct credentials.
  private def direct(c: AnyRef): Option[String] =
    try {
      def get(name: String): String = c.getClass.getMethod(name).invoke(c) match {
        case null => ""
        case v    => v.toString
      }
      val host = get("host")
      val user = get("userName")
      if (host.isEmpty || user.isEmpty) None
      else Some(JvmupJson.obj(Seq(
        "host" -> JvmupJson.q(host),
        "realm" -> JvmupJson.q(get("realm")),
        "username" -> JvmupJson.q(user),
        "password" -> JvmupJson.q(get("passwd"))
      )))
    } catch { case NonFatal(_) => None }
}

// The proxy system properties of sbt's JVM, which coursier uses, and the
// JDK's redirect limit, which Ivy's requests follow, wherever
// the launcher took them from (.jvmopts, .sbtopts, the global sbtopts,
// JAVA_OPTS, SBT_OPTS), written to a file jvmup created for them: they may
// hold a proxy password. With them the JDK's authentication settings, which
// Ivy (useCoursier := false) answers challenges with. jvmup reads the same
// keys (extract.ProxyKeys, extract.JDKAuthKeys and extract.CoursierRetryKeys).
object JvmupProxy {
  private val keys = Seq(
    "https.proxyHost", "https.proxyPort", "http.proxyHost", "http.proxyPort", "http.nonProxyHosts",
    "https.proxyUser", "https.proxyPassword", "http.proxyUser", "http.proxyPassword",
    "proxyHost", "proxyPort", "socksProxyHost", "socksProxyPort", "socksNonProxyHosts", "socksProxyVersion",
    "user.name", "java.home", "http.maxRedirects",
    "jdk.http.auth.tunneling.disabledSchemes", "jdk.http.auth.proxying.disabledSchemes", "http.auth.preference"
  ) ++ Seq(
    // coursier's retry settings, under the names sbt's shaded coursier
    // reads (extract.CoursierRetryKeys).
    "max-http-retry-after", "max-throttle-wait", "exception-retry",
    "exception-retry-backoff-initial-delay", "exception-retry-backoff-multiplier",
    "exception-retry-backoff-max-delay", "http-retry-backoff-initial-delay",
    "http-retry-backoff-max-delay", "retry-throttle-initial-delay", "retry-throttle-max-delay"
  ).map("lmcoursier.internal.shaded.coursier." + _)

  def write(file: File): Unit =
    if (file.isFile) {
      try {
        val entries = keys.flatMap(k => Option(System.getProperty(k)).map(v => JvmupJson.q(k) + ":" + JvmupJson.q(v)))
        java.nio.file.Files.write(file.toPath, entries.mkString("{", ",", "}").getBytes("UTF-8"))
      } catch { case NonFatal(_) => }
    }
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
              "dependencies" -> deps.mkString("[", ",", "]"),
              "overrides" -> JvmupJson.overrides(e2.getOpt(r / dependencyOverrides).getOrElse(Nil), v, sbv)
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

  // dependencyOverrides, but for the one sbt adds to each sbt plugin's
  // project: scripted-plugin at its own version.
  def overrides(ms: Iterable[ModuleID], sv: String, sbv: String): String =
    ms.toSeq.filterNot(m => m.organization == "org.scala-sbt" && m.name == "scripted-plugin")
      .map(m => module(m, sv, sbv)).mkString("[", ",", "]")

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

  private def iBiblio(c: Class[?]): Boolean =
    c != null && (c.getName == "org.apache.ivy.plugins.resolver.IBiblioResolver" || iBiblio(c.getSuperclass))

  // The resolvers of rs that repos leaves out, but for the inter-project one
  // and local ones (FileRepository, a file: URL). ivy marks those that only
  // Ivy asks: sbt's coursier takes Ivy's IBiblioResolver and a URLRepository
  // with one pattern of each kind, and ignores the others (sftp, ssh, a
  // chain: "Unrecognized repository", sbt 1.13.2 and 2.1.4).
  def unsearched(rs: Seq[Resolver]): String =
    rs.flatMap {
      case _: MavenRepository => Nil
      case r: URLRepository =>
        val ps = r.patterns.ivyPatterns ++ r.patterns.artifactPatterns
        if (repos(Seq(r)) != "[]" || ps.isEmpty || ps.forall(_.startsWith("file:"))) Nil
        else Seq((r.name, r.patterns.ivyPatterns.size != 1 || r.patterns.artifactPatterns.size != 1))
      case r if r.name == "inter-project" || r.getClass.getSimpleName == "FileRepository" => Nil
      case r: RawRepository => Seq((r.name, !iBiblio(r.resolver.getClass)))
      case r => Seq((r.name, true))
    }.map { case (name, ivy) => obj(Seq("name" -> q(name), "ivy" -> ivy.toString)) }.mkString("[", ",", "]")
}
