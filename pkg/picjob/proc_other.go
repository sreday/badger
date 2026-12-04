//go:build !unix

package picjob

import (
	"os"
	"os/signal"
)

func selfPeak() int64 { return 0 }

func childPeak(*os.ProcessState) int64 { return 0 }

func stopSignal() <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	return c
}

func askToStop(p *os.Process) { p.Kill() }
