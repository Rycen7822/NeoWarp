package main

import (
	"flag"
	"fmt"
)

const version = "1.0.0-dev"

func main() {
	showVersion := flag.Bool("version", false, "print neowarpd version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("neowarpd %s\n", version)
		return
	}
	fmt.Printf("neowarpd %s (persistent scheduler bootstrap)\n", version)
}
