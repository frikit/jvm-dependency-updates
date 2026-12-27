package extract

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Command returns the exec.Cmd that runs a build tool in dir, like
// exec.CommandContext with Dir set. On Windows a batch file (gradlew.bat, mvnw.cmd,
// mill.bat, sbt.bat, or mvn.cmd and gradle.bat found on PATH) runs through
// cmd.exe, which mangles the command line Go builds for it: it strips the
// first and last quote when the line starts with one, which breaks a launcher
// path with spaces, and the batch file splits unquoted arguments at '=', ','
// and ';'. Command runs such a file as
//
//	cmd.exe /d /s /c "<launcher and arguments, each quoted>"
//
// so every argument arrives as one. It fails (when the command starts) for an
// argument cmd.exe would change whatever the quoting: one with '%' or a line
// break, or with a cmd.exe operator outside quotes.
//
// A relative name with a separator (--command .\gradlew) is looked up in dir
// with the Windows extensions, as exec.Cmd.Start would do, so that it is
// wrapped as well.
func Command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if cmd.Err == nil && isRelativePath(name) {
		if path, err := lookPathIn(dir, name); err == nil && isBatchFile(path) {
			cmd.Path = path
		}
	}
	if cmd.Err == nil && isBatchFile(cmd.Path) {
		wrapBatch(cmd, args)
	}
	return cmd
}

// OnPath returns the error of exec.LookPath (exec.ErrNotFound) when Command
// would look the build tool name up on PATH and not find it. An exporter asks
// before anything else: a tool that never ran has printed nothing to mask.
func OnPath(ctx context.Context, dir, name string) error { return Command(ctx, dir, name).Err }

// isRelativePath reports whether name is a relative path rather than a
// command name to look up on PATH.
func isRelativePath(name string) bool {
	return !filepath.IsAbs(name) && strings.ContainsAny(name, `/`+string(filepath.Separator))
}

// lookPathIn finds the relative path name in dir, adding the executable
// extensions on Windows.
func lookPathIn(dir, name string) (string, error) {
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	return exec.LookPath(filepath.Join(dir, name))
}

// isBatchFile reports whether path is a Windows batch file.
func isBatchFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".bat" || ext == ".cmd"
}

// comSpec returns the path of cmd.exe.
func comSpec() string {
	if c := os.Getenv("ComSpec"); c != "" {
		return c
	}
	return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
}

// batchCommandLine returns the command line, without cmd.exe /d /s /c and the
// outer quotes, that runs the batch file path with args.
func batchCommandLine(path string, args []string) (string, error) {
	parts := []string{quoteArg(path)}
	for _, a := range args {
		if strings.ContainsAny(a, "%\r\n\x00") {
			return "", fmt.Errorf("cannot pass %q to %s: cmd.exe would change it", a, filepath.Base(path))
		}
		parts = append(parts, quoteArg(a))
	}
	line := strings.Join(parts, " ")
	// cmd.exe sees every '"' as the start or end of a quoted part; a
	// backslash does not escape it. An operator outside quotes would run.
	quoted := false
	for _, c := range line {
		switch {
		case c == '"':
			quoted = !quoted
		case !quoted && strings.ContainsRune("&|<>^()", c):
			return "", fmt.Errorf("cannot pass %q to %s: cmd.exe would read %q in it as an operator", strings.Join(args, " "), filepath.Base(path), c)
		}
	}
	return line, nil
}

// quoteArg quotes s by the rules the C runtime uses to split a command line
// (a quote is \", backslashes before a quote are doubled), and always, so
// that cmd.exe and the batch file keep spaces, '=', ',' and ';' in it.
func quoteArg(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(s[i])
	}
	b.WriteString(strings.Repeat(`\`, slashes))
	b.WriteByte('"')
	return b.String()
}
