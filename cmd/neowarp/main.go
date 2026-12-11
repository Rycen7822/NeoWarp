package main

import (
	"flag"
	"fmt"
)

const version = "1.0.0-dev"

func main() {
	showVersion := flag.Bool("version", false, "print NeoWarp version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("neowarp %s\n", version)
		return
	}
	fmt.Printf("neowarp %s (native desktop entrypoint bootstrap)\n", version)
}
