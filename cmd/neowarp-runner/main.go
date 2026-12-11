package main

import (
	"flag"
	"fmt"
)

const version = "1.0.0-dev"

func main() {
	showVersion := flag.Bool("version", false, "print neowarp-runner version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("neowarp-runner %s\n", version)
		return
	}
	fmt.Printf("neowarp-runner %s (VT-free runner bootstrap)\n", version)
}
