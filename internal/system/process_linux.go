package system

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func readProcess() Process {
	var process Process
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		seconds := time.Duration(usage.Utime.Nano() + usage.Stime.Nano()).Seconds()
		process.CPUSeconds = &seconds
	}

	// statm reports the current resident set in pages rather than a peak.
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 2 {
			bytes, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil && bytes <= ^uint64(0)/uint64(os.Getpagesize()) {
				bytes *= uint64(os.Getpagesize())
				process.MemoryBytes = &bytes
				process.MemorySource = "/proc/self/statm"
			}
		}
	}
	return process
}
