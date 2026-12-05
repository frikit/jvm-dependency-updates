// Package maven exports declarations from Maven reactor builds.
package maven

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const effectiveGoal = "org.apache.maven.plugins:maven-help-plugin:3.6.0:effective-pom"

type Extractor struct{}

var _ extract.Extractor = Extractor{}

func (Extractor) Name() string { return "maven" }

func (Extractor) Detect(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, "pom.xml"))
	return err == nil && fi.Mode().IsRegular()
}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "jvmup-maven-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	command := opts.Command
	if command == "" {
		command = "mvn"
		if _, err := os.Stat(filepath.Join(root, "mvnw")); err == nil {
			command = "./mvnw"
		}
	}
	output := filepath.Join(tmp, "effective.xml")
	cmd := exec.CommandContext(ctx, command, "-q", "-B", effectiveGoal, "-Doutput="+output, "-Dverbose")
	cmd.Dir = root
	var tail logTail
	cmd.Stdout = &tail
	if opts.Log != nil {
		cmd.Stdout = io.MultiWriter(&tail, opts.Log)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("Maven effective-pom in %s (%s): %w\n%s", root, command, err, strings.TrimSpace(string(tail)))
	}

	xmlFile, err := os.Open(output)
	if err != nil {
		return nil, err
	}
	defer xmlFile.Close()
	p, err := readProject(root, xmlFile)
	if err != nil {
		return nil, fmt.Errorf("read Maven reactor %s: %w", root, err)
	}

	// The help plugin supplies XML. The Go adapter writes the shared JSON contract.
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	modelFile := filepath.Join(tmp, "model.json")
	if err := os.WriteFile(modelFile, payload, 0600); err != nil {
		return nil, err
	}
	file, err := os.Open(modelFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var project model.Project
	if err := json.NewDecoder(file).Decode(&project); err != nil {
		return nil, err
	}
	return &project, nil
}

type logTail []byte

func (tail *logTail) Write(p []byte) (int, error) {
	const limit = 8192
	n := len(p)
	if n >= limit {
		*tail = append((*tail)[:0], p[n-limit:]...)
	} else {
		if excess := len(*tail) + n - limit; excess > 0 {
			*tail = (*tail)[:copy(*tail, (*tail)[excess:])]
		}
		*tail = append(*tail, p...)
	}
	return n, nil
}
