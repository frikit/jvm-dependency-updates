package jvmup

import coursier.Repository
import coursier.core.Authentication
import coursier.ivy.IvyRepository
import coursier.maven.MavenRepository
import mill.*
import mill.api.{Discover, Evaluator, ExternalModule, SelectMode}
import mill.javalib.CoursierModule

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
 * Credentials (a repository's coursier Authentication) are written only
 * when JVMUP_MILL_CREDENTIALS is "1". Nothing is printed: jvmup creates the
 * output file, readable only by the user, and deletes it.
 *
 * Rebuild the jar with scripts/build-mill-plugin.sh after changing this file.
 */
object MillRepositories extends ExternalModule {

  def write(ev: Evaluator): Task.Command[Unit] = Task.Command(exclusive = true) {
    val env = Task.env
    val output = env.getOrElse("JVMUP_MILL_OUTPUT", sys.error("JVMUP_MILL_OUTPUT is not set"))
    val withAuth = env.get("JVMUP_MILL_CREDENTIALS").contains("1")

    // The default repositories as coursier reads them now (with jvmup's
    // entry first) and as it would read them without it. Mill 1.0.0 ships a
    // coursier without CoursierEnv; there only a list that starts from the
    // user's own COURSIER_REPOSITORIES is known to be exact.
    val ours = env.getOrElse("JVMUP_MILL_REPOSITORY", "").stripSuffix("/")
    val orig = env.get("JVMUP_MILL_COURSIER_REPOSITORIES").filter(_.trim.nonEmpty)
    val (current, original, defaultsError) =
      try {
        (
          CoursierDefaults(env, env.get("COURSIER_REPOSITORIES")),
          CoursierDefaults(env, orig),
          ""
        )
      } catch {
        case e: Throwable => (Nil, Nil, "cannot read coursier's default repositories: " + e)
      }
    def isOurs(r: Repository): Boolean = r match {
      case m: MavenRepository => ours.nonEmpty && m.root.stripSuffix("/") == ours
      case _ => false
    }

    val modules = ev.resolveModulesOrTasks(Seq("__"), SelectMode.Multi).toOption.toSeq.flatten
      .collect { case Left(m: CoursierModule) => m }
      .distinct

    // One module at a time, so that one failing repositoriesTask does not
    // lose the others.
    val entries = modules.map { m =>
      val name = m.moduleSegments.render
      val result =
        try {
          ev.execute(Seq(m.repositoriesTask)).values match {
            case mill.api.Result.Success(Seq(repos)) => Right(repos)
            case other => Left(other.toString)
          }
        } catch { case e: Throwable => Left(e.toString) }
      result match {
        case Left(err) =>
          obj(Seq("name" -> str(name), "error" -> str(firstLine(err))))
        case Right(repos) =>
          val (list, exact) =
            if (defaultsError.isEmpty) restore(repos, current, original, isOurs)
            else (repos.filterNot(isOurs), orig.nonEmpty)
          obj(Seq(
            "name" -> str(name),
            "exact" -> exact.toString,
            "repositories" -> list.map(repo(_, withAuth)).mkString("[", ",", "]")
          ))
      }
    }
    val json = obj(Seq(
      "defaultsError" -> str(defaultsError),
      "modules" -> entries.mkString("[", ",", "]")
    ))
    Files.write(
      Paths.get(output),
      json.getBytes(StandardCharsets.UTF_8),
      StandardOpenOption.WRITE,
      StandardOpenOption.TRUNCATE_EXISTING
    )
    ()
  }

  /**
   * Puts back the default repositories coursier would have used without
   * jvmup's entry. When the current defaults are jvmup's entry followed by
   * the original ones, dropping the entry is enough; otherwise the current
   * defaults must be found in the list as one block, which is replaced.
   */
  def restore(
      repos: Seq[Repository],
      current: Seq[Repository],
      original: Seq[Repository],
      isOurs: Repository => Boolean
  ): (Seq[Repository], Boolean) = {
    if (current.headOption.exists(isOurs) && current.tail == original)
      return (repos.filterNot(isOurs), true)
    val i = if (current.isEmpty) -1 else repos.indexOfSlice(current)
    if (i < 0) (repos.filterNot(isOurs), false)
    else (repos.patch(i, original, current.size), true)
  }

  def repo(r: Repository, withAuth: Boolean): String = r match {
    case m: MavenRepository =>
      obj(Seq("type" -> str("maven"), "root" -> str(m.root)) ++ auth(m.authentication, withAuth))
    case i: IvyRepository =>
      obj(Seq(
        "type" -> str("ivy"),
        "pattern" -> str(i.pattern.string),
        "metadataPattern" -> str(i.metadataPatternOpt.map(_.string).getOrElse(""))
      ) ++ auth(i.authentication, withAuth))
    case other =>
      obj(Seq("type" -> str("other"), "class" -> str(other.getClass.getName)))
  }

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
          "realm" -> str(a.realmOpt.getOrElse(""))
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
