package mill

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// maxBuildFile skips generated or vendored files that cannot be build
// code.
const maxBuildFile = 1 << 20

// maskBuildReads takes as secrets the values that the build code of the
// Mill build in dir reads by name (extract.ReadNames): every *.mill file
// (build.mill and the package.mill files of its folders), build.mill.scala
// and build.sc, and the .scala and .mill files under mill-build/ (the
// meta-build); out/, hidden folders, node_modules and target are skipped.
// It is for a Mill run that failed or was stopped before jvmup's plugin
// reported the credentials Mill resolved. Values come from the environment
// and from the -D options of Mill's JVM: JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS, JAVA_OPTS, and mill-jvm-opts (.mill-jvm-opts,
// .config/mill-jvm-opts or the build header: Mill 1.4.1 takes the first
// that exists; the values of each are masked here, so that one Mill does
// not use cannot hide one it does).
func maskBuildReads(dir string) {
	var env, props []string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != dir && (strings.HasPrefix(name, ".") || name == "out" || name == "node_modules" || name == "target") {
				return filepath.SkipDir
			}
			return nil
		}
		rel := relPath(dir, path)
		meta := strings.HasPrefix(rel, "mill-build/") && strings.HasSuffix(name, ".scala")
		if !strings.HasSuffix(name, ".mill") && rel != "build.mill.scala" && rel != "build.sc" && !meta {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return nil
		}
		if data, err := os.ReadFile(path); err == nil {
			e, p := extract.ReadNames(data)
			env, props = append(env, e...), append(props, p...)
		}
		return nil
	})
	sysProps, _ := extract.LauncherProperties(os.LookupEnv)
	extract.SystemProperties(sysProps, extract.JVMOptions(os.Getenv("JAVA_OPTS")))
	extract.MaskReadValues(env, props, sysProps)
	for _, opt := range launcherOptions(dir, "mill-jvm-opts") {
		one := map[string]string{}
		extract.SystemProperties(one, []string{opt})
		extract.MaskReadValues(nil, props, one)
	}
}
