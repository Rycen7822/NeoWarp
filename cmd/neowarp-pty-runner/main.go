package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/egoist/mygo/plugins/terminal/core"
)

const version = "1.0.0-dev"

type healthReport struct {
	Version     string           `json:"version"`
	VTSupported bool             `json:"vt_supported"`
	VTLoaded    bool             `json:"vt_loaded"`
	VTLibrary   string           `json:"vt_library,omitempty"`
	ConPTYDLL   string           `json:"conpty_dll,omitempty"`
	LiveHandles core.LiveHandles `json:"live_handles"`
}

func main() {
	showVersion := flag.Bool("version", false, "print neowarp-pty-runner version and exit")
	healthCheck := flag.Bool("health", false, "verify headless terminal/core readiness and exit")
	vtLib := flag.String("vt-lib", "", "explicit path to libghostty-vt shared library")
	conptyDLL := flag.String("conpty-dll", "", "explicit path to Windows conpty.dll")
	flag.Parse()

	if *showVersion {
		fmt.Printf("neowarp-pty-runner %s\n", version)
		return
	}
	if *conptyDLL != "" {
		core.SetDefaultConPTYDLL(*conptyDLL)
	}
	if *healthCheck {
		if err := runHealth(*vtLib); err != nil {
			fmt.Fprintf(os.Stderr, "neowarp-pty-runner health check failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	fmt.Printf(
		"neowarp-pty-runner %s (headless terminal core ready; vt_supported=%v)\n",
		version, core.Supported(),
	)
}

func runHealth(vtLib string) error {
	opts := core.LoadOptions{ExplicitPath: vtLib}
	if err := core.Load(opts); err != nil {
		return err
	}
	sess, err := core.NewSession(core.SessionOptions{
		ID:            "health-smoke",
		Offline:       true,
		Cols:          80,
		Rows:          24,
		NoExitMessage: true,
	})
	if err != nil {
		return err
	}
	sess.Feed([]byte("neowarp-pty-runner-ok"))
	if err := sess.Close(); err != nil {
		return err
	}
	rep := healthReport{
		Version:     version,
		VTSupported: core.Supported(),
		VTLoaded:    core.Loaded(),
		VTLibrary:   core.LoadedPath(),
		ConPTYDLL:   core.DefaultConPTYDLL(),
		LiveHandles: core.LiveStats(),
	}
	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(rep)
}
