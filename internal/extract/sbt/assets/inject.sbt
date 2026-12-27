// Injected by jvmup with --addPluginSbtFile for one run. Applies to the meta-build
// (project/). Compiles with Scala 2.12 (sbt 1.x) and Scala 3 (sbt 2.x).

// One folder per meta-build: a ProjectRef to another build loads that
// build's meta-build too, and sbt 1 would compile both into one folder, where
// the last one's classes win. Named by the SHA-256 of its canonical path:
// String.hashCode gives sibling folders Aa and BB one folder.
target := file("@TARGET@") / ("build-" + java.security.MessageDigest.getInstance("SHA-256")
  .digest(baseDirectory.value.getCanonicalPath.getBytes("UTF-8")).take(16).map(b => "%02x".format(b & 0xff)).mkString)

Compile / unmanagedSourceDirectories += file("@SRC@")

Compile / sourceGenerators += Def.task {
  def q(s: String): String = "\"" + s.replace("\\", "\\\\").replace("\"", "\\\"") + "\""
  def obj(fields: Seq[(String, String)]): String = fields.map { case (k, v) => q(k) + ":" + v }.mkString("{", ",", "}")
  val sv = scalaVersion.value
  val sbv = scalaBinaryVersion.value
  def module(m: ModuleID): String = {
    val physical =
      try CrossVersion(m.crossVersion, sv, sbv).map(f => f(m.name)).getOrElse(m.name)
      catch { case _: Throwable => m.name }
    obj(Seq(
      "group" -> q(m.organization),
      "name" -> q(m.name),
      "artifact" -> q(physical),
      "version" -> q(m.revision),
      "crossVersion" -> q(m.crossVersion.getClass.getSimpleName.stripSuffix("$").toLowerCase),
      "scope" -> q(m.configurations.getOrElse("")),
      "attributes" -> obj(m.extraAttributes.toSeq.map { case (k, v) => (k, q(v)) })
    ))
  }
  val deps = libraryDependencies.value.map(module)
  // As JvmupJson.overrides: sbt adds scripted-plugin itself.
  val overrides = dependencyOverrides.value.toSeq
    .filterNot(m => m.organization == "org.scala-sbt" && m.name == "scripted-plugin").map(module)
  val ivyStyle = "[organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)"
  // As sbt's fullResolvers: sbt.override.build.repos=true replaces the
  // build's resolvers with the repositories file.
  val used = bootResolvers.value match {
    case Some(rs) if overrideBuildResolvers.value => rs
    case _ => externalResolvers.value
  }
  val repos = used.flatMap {
    case r: MavenRepository => Seq(obj(Seq("id" -> q(r.name), "url" -> q(r.root))))
    case r: URLRepository =>
      r.patterns.ivyPatterns.headOption.toSeq.flatMap { p =>
        val i = if (p.contains(ivyStyle)) p.indexOf("[organisation]") else -1
        if (i > 0 && !r.patterns.isMavenCompatible) Seq(obj(Seq("id" -> q(r.name), "url" -> q(p.substring(0, i)), "layout" -> q("ivy"))))
        else Nil
      }
    case _ => Nil
  }
  // As JvmupJson.unsearched.
  def iBiblio(c: Class[_]): Boolean =
    c != null && (c.getName == "org.apache.ivy.plugins.resolver.IBiblioResolver" || iBiblio(c.getSuperclass))
  val unsearched = used.flatMap {
    case _: MavenRepository => Nil
    case r: URLRepository =>
      val ps = r.patterns.ivyPatterns ++ r.patterns.artifactPatterns
      val searched = !r.patterns.isMavenCompatible && r.patterns.ivyPatterns.headOption.exists(p => p.contains(ivyStyle) && p.indexOf("[organisation]") > 0)
      if (searched || ps.isEmpty || ps.forall(_.startsWith("file:"))) Nil
      else Seq((r.name, r.patterns.ivyPatterns.size != 1 || r.patterns.artifactPatterns.size != 1))
    case r if r.name == "inter-project" || r.getClass.getSimpleName == "FileRepository" => Nil
    case r: RawRepository => Seq((r.name, !iBiblio(r.resolver.getClass)))
    case r => Seq((r.name, true))
  }.map { case (name, ivy) => obj(Seq("name" -> q(name), "ivy" -> ivy.toString)) }
  // The meta-build's own useCoursier (sbt 1.3 to 1.x), looked up by name:
  // sbt 2 has no Ivy. The build's useCoursier does not reach it.
  val bs = buildStructure.value
  val metaRef = thisProjectRef.value
  val metaUseCoursier =
    try bs.index.keyMap.get("useCoursier").flatMap { k =>
      (metaRef / SettingKey(k.asInstanceOf[AttributeKey[Boolean]])).get(bs.data)
    }.fold("null")(_.toString)
    catch { case _: Throwable => "null" }
  val json = obj(Seq(
    "useCoursier" -> metaUseCoursier,
    "scalaVersion" -> q(sv),
    "scalaBinaryVersion" -> q(sbv),
    "sbtBinaryVersion" -> q(sbtBinaryVersion.value),
    "dependencies" -> deps.mkString("[", ",", "]"),
    "overrides" -> overrides.mkString("[", ",", "]"),
    "repositories" -> repos.mkString("[", ",", "]"),
    "unsearched" -> unsearched.mkString("[", ",", "]")
  ))
  val out = (Compile / sourceManaged).value / "jvmup" / "JvmupMeta.scala"
  // Base64 keeps the generated literal free of any quoting or escape issue.
  val b64 = java.util.Base64.getEncoder.encodeToString(json.getBytes("UTF-8"))
  IO.write(out, "package jvmup\nobject JvmupMeta { val json: String = new String(java.util.Base64.getDecoder.decode(\"" + b64 + "\"), \"UTF-8\") }\n")
  Seq(out)
}.taskValue
