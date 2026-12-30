//go:build !windows

package desktop

func primaryMouseButtonDown() bool {
	return true
}
