package main

import (
	"flag"
	"fmt"
)

const version = "1.0.0-dev"

func main() {
	showVersion := flag.Bool("version", false, "print neowarp-pty-runner version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("neowarp-pty-runner %s\n", version)
		return
	}
	fmt.Printf("neowarp-pty-runner %s (isolated PTY runner bootstrap)\n", version)
}
