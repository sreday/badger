//go:build unix

package picjob

import (
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
)

// selfPeak is this process's peak memory (resident) so far.
//
// On Linux it is read from /proc (VmHWM), not from getrusage: a child there
// borrows its parent's memory until it starts its own program, and
// getrusage counts the parent's size as the child's peak for ever after. A
// worker started by a 250 MB server would look like 250 MB before it did
// anything.
func selfPeak() int64 {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/self/status"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if rest, ok := strings.CutPrefix(line, "VmHWM:"); ok {
					if f := strings.Fields(rest); len(f) >= 1 {
						var kb int64
						for _, c := range f[0] {
							if c < '0' || c > '9' {
								return 0
							}
							kb = kb*10 + int64(c-'0')
						}
						return kb << 10
					}
				}
			}
		}
		return 0
	}
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return int64(ru.Maxrss) // bytes on Apple's systems
}

// childPeak is a finished child's peak memory as the system counted it
// (getrusage), for a worker that could not say it itself. 0 on Linux, where
// that figure includes the parent (see selfPeak).
func childPeak(ps *os.ProcessState) int64 {
	if runtime.GOOS != "darwin" {
		return 0
	}
	if ru, ok := ps.SysUsage().(*syscall.Rusage); ok && ru != nil {
		return int64(ru.Maxrss)
	}
	return 0
}

func stopSignal() <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, os.Interrupt)
	return c
}

// askToStop tells a worker to stop (it notes that and exits).
func askToStop(p *os.Process) { p.Signal(syscall.SIGTERM) }
