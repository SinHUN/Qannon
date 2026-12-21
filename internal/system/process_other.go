//go:build !linux

package system

func readProcess() Process {
	return Process{}
}
