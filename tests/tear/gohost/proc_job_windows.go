//go:build windows

package main

import "github.com/Rycen7822/NeoWarp/internal/procutil"

func jobContainsProcess(j *procutil.Job, pid int) (bool, error) {
	return j.ContainsProcess(pid)
}
