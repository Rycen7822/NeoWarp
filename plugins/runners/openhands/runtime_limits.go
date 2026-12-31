package main

import (
	"os"
	"runtime"
	"runtime/debug"
)

func applyDefaultRuntimeLimits(maxProcs, gcPct int, memLimitBytes int64) {
	if maxProcs > 0 {
		if _, set := os.LookupEnv("GOMAXPROCS"); !set {
			runtime.GOMAXPROCS(min(runtime.NumCPU(), maxProcs))
		}
	}
	if gcPct > 0 {
		if _, set := os.LookupEnv("GOGC"); !set {
			debug.SetGCPercent(gcPct)
		}
	}
	if memLimitBytes > 0 {
		if _, set := os.LookupEnv("GOMEMLIMIT"); !set {
			debug.SetMemoryLimit(memLimitBytes)
		}
	}
}
