package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/frikit/jvmup/internal/extract"
	"github.com/frikit/jvmup/internal/extract/mill"
	"github.com/frikit/jvmup/internal/extract/sbt"
)

var extractors = []extract.Extractor{
	sbt.Extractor{},
	mill.Extractor{},
}

func main() {
	verbose := flag.Bool("v", false, "show build tool output")
	flag.Parse()
	dir := "."
	if flag.NArg() > 0 {
		dir = flag.Arg(0)
	}
	var log io.Writer
	if *verbose {
		log = os.Stderr
	}
	for _, e := range extractors {
		if e.Detect(dir) {
			p, err := e.Extract(context.Background(), dir, extract.Options{Log: log})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			enc.Encode(p)
			return
		}
	}
	fmt.Fprintln(os.Stderr, "no supported build found in", dir)
	os.Exit(2)
}
