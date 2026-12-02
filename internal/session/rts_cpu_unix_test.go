//go:build unix

package session

import (
	"syscall"
	"time"
)

// childCPU sums user and system CPU for all children waited for by this process.
func childCPU() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ru); err != nil {
		return -1
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
