package jvmup

import coursier.Repository
import coursier.core.Authentication
import coursier.ivy.IvyRepository
import coursier.maven.MavenRepository
import mill.*
import mill.api.{Discover, Evaluator, ExternalModule, SelectMode}
import mill.javalib.{CoursierModule, JavaModule}

import java.nio.charset.StandardCharsets
import java.nio.file.{Files, Paths, StandardOpenOption}

/**
 * jvmup's Mill plugin. It writes the repositories each module resolves with
 * (its repositoriesTask, an anonymous task that `mill show` cannot read) to
 * the file named by JVMUP_MILL_OUTPUT, as JSON.
 *
 * jvmup loads this jar with --import from a temporary repository that it
 * puts in front of COURSIER_REPOSITORIES (JVMUP_MILL_REPOSITORY; the user's
 * own value, if any, is in JVMUP_MILL_COURSIER_REPOSITORIES). That entry is
 * taken out again here, and the default repositories coursier would have
 * used without it are put back, so the list is the one Mill resolves with.
 * A module whose list cannot be put back that way is marked "exact": false.
 *
 * It writes the BOM modules each module takes versions from too (its
 * bomModuleDeps, which is no task).
 *
 * With JVMUP_MILL_META set to "1", it also writes the repositories of the
 * meta-build (build plugins), whose `repositories` jvmup read with
 * --meta-level 1 and passes in JVMUP_MILL_META_REPOSITORIES, one per line:
 * the meta-build resolves with those followed by Mill's default
 * repositories, which a module of this plugin that adds none reads. The
 * plugin cannot run at meta-level 1 itself: --import only reaches the
 * build's own class path.
 *
 * It also writes Mill's default repositories ("defaults"), the list a
 * module that adds none resolves with: Mill resolves its own jars and
 * scalafmt from those alone.
 *
 * Credentials (a repository's coursier Authentication) are written only
 * when JVMUP_MILL_CREDENTIALS is "1", and so are the JVM's proxy settings:
 * the system properties named in JVMUP_MILL_PROPERTIES (comma-separated),
 * as coursier's requests in this JVM see them, java.home included (the
 * JDK's net.properties). Nothing is printed: jvmup creates the output
 * file, readable only by the user, and deletes it.
 *
 * Rebuild the jar with scripts/build-mill-plugin.sh after changing this file.
 */
object MillRepositories extends ExternalModule {

  /** A module that adds no repositories: its list is Mill's defaults. */
  object defaults extends CoursierModule

  def write(ev: Evaluator): Task.Command[Unit] = Task.Command(exclusive = true) {
    val env = Task.env
    val output = env.getOrElse("JVMUP_MILL_OUTPUT", sys.error("JVMUP_MILL_OUTPUT is not set"))
    val withAuth = env.get("JVMUP_MILL_CREDENTIALS").contains("1")

    // The default repositories as coursier reads them now (with jvmup's
    // entry first) and as it would read them without it, by each way Mill
    // reads them: CoursierEnv for Mill 1.0.6 and later, coursier's Resolve
    // for Mill 1.0.0 to 1.0.5 (Mill 1.0.0 ships a coursier without
    // CoursierEnv).
    val ours = env.getOrElse("JVMUP_MILL_REPOSITORY", "").stripSuffix("/")
    val orig = env.get("JVMUP_MILL_COURSIER_REPOSITORIES").filter(_.trim.nonEmpty)
    var errors = Seq.empty[String]
    def attempt(what: String)(f: => (Seq[Repository], Seq[Repository])) =
      try Some(f)
      catch { case e: Throwable => errors :+= what + ": " + e; None }
    val candidates = Seq(
      attempt("CoursierEnv")(
        (CoursierDefaults(env, env.get("COURSIER_REPOSITORIES")), CoursierDefaults(env, orig))
      ),
      attempt("Resolve")(ResolveDefaults(orig))
    ).flatten
    val defaultsError =
      if (candidates.isEmpty) "cannot read coursier's default repositories: " + errors.mkString("; ")
      else ""
    def isOurs(r: Repository): Boolean = r match {
      case m: MavenRepository => ours.nonEmpty && m.root.stripSuffix("/") == ours
      case _ => false
    }
    def entry(
        name: String,
        result: Either[String, Seq[Repository]],
        more: Seq[(String, String)] = Nil
    ): String = result match {
      case Left(err) =>
        obj(Seq("name" -> str(name), "error" -> str(firstLine(err))) ++ more)
      case Right(repos) =>
        val (list, exact) =
          if (candidates.nonEmpty) restore(repos, candidates, isOurs)
          else (repos.filterNot(isOurs), orig.nonEmpty)
        obj(Seq(
          "name" -> str(name),
          "exact" -> exact.toString,
          "repositories" -> list.map(repo(_, withAuth)).mkString("[", ",", "]")
        ) ++ more)
    }
    def evaluate(task: Task[Seq[Repository]]): Either[String, Seq[Repository]] =
      try {
        ev.execute(Seq(task)).values match {
          case mill.api.Result.Success(Seq(repos)) => Right(repos)
          case other => Left(other.toString)
        }
      } catch { case e: Throwable => Left(e.toString) }

    val modules = ev.resolveModulesOrTasks(Seq("__"), SelectMode.Multi).toOption.toSeq.flatten
      .collect { case Left(m: CoursierModule) => m }
      .distinct

    // One module at a time, so that one failing repositoriesTask does not
    // lose the others.
    val entries = modules.map(m =>
      entry(m.moduleSegments.render, evaluate(m.repositoriesTask), bomModules(m))
    )

    val meta =
      if (!env.get("JVMUP_MILL_META").contains("1")) Nil
      else {
        val strings = env.getOrElse("JVMUP_MILL_META_REPOSITORIES", "")
          .split("\n").toSeq.map(_.trim).filter(_.nonEmpty)
        // Parsed as Mill's Jvm.reposFromStrings does.
        val result =
          try {
            coursier.parse.RepositoryParser.repositories(strings).either match {
              case Right(declared) => evaluate(defaults.repositoriesTask).map(declared ++ _)
              case Left(errs) => Left("invalid repository string: " + errs.mkString("; "))
            }
          } catch { case e: Throwable => Left(e.toString) }
        Seq("meta" -> entry("mill-build", result))
      }

    // Mill's default repositories alone, which Mill's own jars and
    // scalafmt resolve from.
    val defaultsEntry = entry("defaults", evaluate(defaults.repositoriesTask))

    // The JVM's proxy settings: the same in this run as in the daemon's,
    // which sets the launcher's properties before each command. They may
    // hold a proxy password.
    val properties =
      if (!withAuth) Nil
      else {
        val names = env.getOrElse("JVMUP_MILL_PROPERTIES", "").split(",").toSeq.map(_.trim).filter(_.nonEmpty)
        Seq("properties" -> obj(names.flatMap(k => sys.props.get(k).map(v => k -> str(v)))))
      }

    val json = obj(Seq(
      "defaultsError" -> str(defaultsError),
      "modules" -> entries.mkString("[", ",", "]"),
      "defaults" -> defaultsEntry
    ) ++ meta ++ properties)
    Files.write(
      Paths.get(output),
      json.getBytes(StandardCharsets.UTF_8),
      StandardOpenOption.WRITE,
      StandardOpenOption.TRUNCATE_EXISTING
    )
    ()
  }

  /** The names of m's bomModuleDeps, if any; none for a cycle of them. */
  def bomModules(m: CoursierModule): Seq[(String, String)] = {
    val names = m match {
      case j: JavaModule =>
        try j.bomModuleDepsChecked.map(_.moduleSegments.render)
        catch { case _: Throwable => Nil }
      case _ => Nil
    }
    if (names.isEmpty) Nil else Seq("bomModules" -> names.map(str).mkString("[", ",", "]"))
  }

  /**
   * Puts back the default repositories coursier would have used without
   * jvmup's entry, with the first pair of (current, original) defaults that
   * fits. When the current defaults are jvmup's entry followed by the
   * original ones, dropping the entry is enough; otherwise the current
   * defaults must be found in the list as one block, which is replaced.
   */
  def restore(
      repos: Seq[Repository],
      candidates: Seq[(Seq[Repository], Seq[Repository])],
      isOurs: Repository => Boolean
  ): (Seq[Repository], Boolean) =
    candidates.iterator.flatMap { case (current, original) =>
      if (current.headOption.exists(isOurs) && current.tail == original)
        Some(repos.filterNot(isOurs))
      else {
        val i = if (current.isEmpty) -1 else repos.indexOfSlice(current)
        if (i < 0) None else Some(repos.patch(i, original, current.size))
      }
    }.nextOption() match {
      case Some(list) => (list, true)
      case None => (repos.filterNot(isOurs), false)
    }

  def repo(r: Repository, withAuth: Boolean): String = r match {
    case m: MavenRepository =>
      obj(Seq("type" -> str("maven"), "root" -> str(m.root)) ++ auth(m.authentication, withAuth))
    case i: IvyRepository =>
      obj(Seq(
        "type" -> str("ivy"),
        "pattern" -> str(i.pattern.string),
        "listing" -> str(listing(i))
      ) ++ auth(i.authentication, withAuth))
    case other =>
      obj(Seq("type" -> str("other"), "class" -> str(other.getClass.getName)))
  }

  /**
   * The folder coursier lists for a module's revisions: the metadata
   * pattern up to [revision], with the organisation as \u0001o (\u0001p for
   * [orgPath]) and the module as \u0001m. Optional parts that need other
   * variables drop out, as for a Mill dependency, which sets none. "" when
   * coursier cannot list revisions there.
   */
  def listing(i: IvyRepository): String =
    try {
      i.revisionListingPatternOpt
        .flatMap(_.substituteVariables(Map(
          "organisation" -> "\u0001o",
          "organization" -> "\u0001o",
          "orgPath" -> "\u0001p",
          "module" -> "\u0001m"
        )).toOption)
        .filter(_.endsWith("/"))
        .getOrElse("")
    } catch { case _: Throwable => "" }

  def auth(a: Option[Authentication], withAuth: Boolean): Seq[(String, String)] = a match {
    case Some(a) if withAuth =>
      // user is the accessor every coursier of Mill 1.x has; newer ones
      // throw from it when there is no user.
      val user = try a.user catch { case _: Throwable => "" }
      // allHttpHeaders starts with the Basic header coursier builds from the
      // user and password; the rest are the repository's own headers.
      val all = a.allHttpHeaders
      val headers = if (user.nonEmpty && a.passwordOpt.nonEmpty) all.drop(1) else all
      Seq(
        "auth" -> obj(Seq(
          "user" -> str(user),
          "password" -> str(a.passwordOpt.getOrElse("")),
          "headers" -> headers.map { case (k, v) => s"[${str(k)},${str(v)}]" }.mkString("[", ",", "]"),
          "realm" -> str(a.realmOpt.getOrElse("")),
          // Held back, with realm, until the repository asks (CacheUrl).
          "optional" -> a.optional.toString,
          // Whether CacheUrl passes them on a redirect, and only to https.
          "passOnRedirect" -> a.passOnRedirect.toString,
          "httpsOnly" -> a.httpsOnly.toString
        ))
      )
    case Some(_) => Seq("authenticated" -> "true")
    case None => Nil
  }

  def firstLine(s: String): String = s.linesIterator.nextOption().getOrElse("")

  def obj(fields: Seq[(String, String)]): String =
    fields.map { case (k, v) => str(k) + ":" + v }.mkString("{", ",", "}")

  def str(s: String): String = {
    val b = new StringBuilder("\"")
    s.foreach {
      case '"' => b.append("\\\"")
      case '\\' => b.append("\\\\")
      case c if c < ' ' || c == ' ' || c == ' ' => b.append(f"\\u${c.toInt}%04x")
      case c => b.append(c)
    }
    b.append('"').toString
  }

  lazy val millDiscover = Discover[this.type]
}

/** Kept apart, so that a coursier without CoursierEnv fails only here. */
object CoursierDefaults {
  import coursier.CoursierEnv
  import coursier.util.EnvValues

  def apply(env: Map[String, String], repositories: Option[String]): Seq[Repository] =
    CoursierEnv.defaultRepositories(
      EnvValues(repositories, sys.props.get(CoursierEnv.repositories.propName)),
      EnvValues(
        env.get(CoursierEnv.scalaCliConfig.envName),
        sys.props.get(CoursierEnv.scalaCliConfig.propName)
      )
    )
}

/**
 * The default repositories as Mill 1.0.0 to 1.0.5 read them, through
 * coursier's Resolve (current, original): COURSIER_REPOSITORIES, else the
 * coursier.repositories property, else ivy2Local and Maven Central, with
 * the repositories of a scala-cli config file first and mirrors applied.
 */
object ResolveDefaults {
  import coursier.{LocalRepositories, Repositories, Resolve}
  import coursier.parse.RepositoryParser
  import scala.concurrent.Await
  import scala.concurrent.duration.Duration

  def apply(original: Option[String]): (Seq[Repository], Seq[Repository]) = {
    val resolve = Resolve()
    def run(r: Resolve[coursier.util.Task]): Seq[Repository] =
      Await.result(r.finalRepositories.future()(using r.cache.ec), Duration.Inf)
    val defaults = original.flatMap(parse)
      .orElse(sys.props.get("coursier.repositories").map(_.trim).filter(_.nonEmpty).flatMap(parse))
      .getOrElse(Seq(LocalRepositories.ivy2Local, Repositories.central))
    (run(resolve), run(resolve.withRepositories(defaults)))
  }

  /** Splits as coursier does: at whitespace when there is any, else at |. */
  def parse(s: String): Option[Seq[Repository]] = {
    val t = s.trim
    val l =
      if ("\\s".r.findFirstIn(t).isEmpty) t.split('|').toSeq.filter(_.nonEmpty)
      else t.split("\\s+").toSeq.filter(_.nonEmpty)
    RepositoryParser.repositories(l).either.toOption
  }
}
