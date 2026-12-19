package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Rycen7822/NeoWarp/internal/buildinfo"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/runner/novt"
)

var version = buildinfo.Version

func main() {
	showVersion := flag.Bool("version", false, "print neowarp-runner version and exit")
	serve := flag.Bool("serve", false, "serve runnerv1 protocol over stdio")
	flag.Parse()

	if *showVersion {
		fmt.Printf("neowarp-runner %s\n", version)
		return
	}
	if !*serve {
		fmt.Printf("neowarp-runner %s (VT-free runner; pass -serve for stdio protocol)\n", version)
		return
	}

	transport := mux.NewStdioTransport(os.Stdin, os.Stdout, nil)
	err := novt.Serve(context.Background(), transport, novt.ServerOptions{
		Version:   version,
		LogWriter: os.Stderr,
	})
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "neowarp-runner: %v\n", err)
		os.Exit(1)
	}
}
