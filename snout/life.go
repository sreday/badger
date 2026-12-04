package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sreday/badger/web"
)

// Stopping without cutting work off. Every deploy restarts the server (up
// to 47 times a day), and the process used to end the instant it was told
// to: open requests dropped, background steps cut halfway. Now, on SIGTERM
// or SIGINT:
//  1. no new background step starts (web.Life), the loops wake and end;
//  2. the steps in flight get up to jobsLimit to finish, while pages are
//     still served;
//  3. the door closes and the requests in flight get up to httpLimit.
//
// The unit's TimeoutStopSec must be longer than the two together.
const (
	jobsLimit = 20 * time.Second
	httpLimit = 20 * time.Second
)

// serve answers on ln until stop closes, then stops as described above.
// The error is the listener's, nil after a clean stop.
func serve(life *web.Life, ln net.Listener, h http.Handler, stop <-chan struct{}, jobs, reqs time.Duration) error {
	hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- hs.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-stop:
	}
	began := time.Now()
	life.Stop()
	if running := life.Running(); len(running) > 0 {
		log.Printf("stopping: no new background work, waiting for: %s", strings.Join(running, "; "))
	} else {
		log.Printf("stopping: no new background work, none in flight")
	}
	cut := !life.Wait(jobs)
	left := strings.Join(life.Running(), "; ")
	if cut {
		log.Printf("stopping: still running after %s, not waiting longer: %s", jobs, left)
	}
	ctx, cancel := context.WithTimeout(context.Background(), reqs)
	defer cancel()
	if err := hs.Shutdown(ctx); err != nil {
		log.Printf("stopping: requests still open after %s, closing them", reqs)
		hs.Close()
	}
	if err := <-failed; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if cut {
		log.Printf("stopped in %s; cut off: %s", time.Since(began).Round(time.Millisecond), left)
	} else {
		log.Printf("stopped cleanly in %s", time.Since(began).Round(time.Millisecond))
	}
	return nil
}
