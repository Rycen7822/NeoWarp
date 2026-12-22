//go:build !windows

package main

import "github.com/Rycen7822/NeoWarp/platform/procutil"

func jobContainsProcess(_ *procutil.Job, _ int) (bool, error) {
	return true, nil
}
