// Package picjob runs heavy picture work outside the server.
//
// Postmortem 2026-12-01: headshot picture work ran inside the one snout
// process on a 1 GB machine, used all of its memory and froze the box twice
// (about 45 minutes); the same card ran again 21 seconds after the restart.
//
// Now the heavy steps run in a short-lived child: the same binary, started
// as "<binary> picture-worker <job folder>". One child at a time, so its
// memory is its own:
//
//   - on the server it runs in its own systemd scope (systemd-run --user
//     --scope) with a kernel memory cap, no swap and a low CPU weight;
//   - where that is not available (a Mac, tests, a server without the user
//     manager) it is a plain child with a watchdog on its own peak memory.
//
// Either way Go's soft limit (GOMEMLIMIT) is set to 70% of the allowance.
//
// A child that is killed or fails makes its job fail with a plain reason.
// The failure is written down per job key (marks.json): after one failure
// the job may run once more, and not before a wait; after two it is parked
// until somebody asks again. A job that was running when the server itself
// stopped also waits, so nothing runs seconds after a restart.
package picjob

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Arg is the command line word that starts the binary as a worker.
const Arg = "picture-worker"

// Op is one kind of picture work. It runs in the worker, reads and writes
// the files its args name, and returns what the server needs to know.
type Op func(args json.RawMessage) (any, error)

var ops = map[string]Op{"ping": ping}

// Register adds an op; call it from init.
func Register(name string, op Op) { ops[name] = op }

const (
	// DefaultLimit is the worker's memory allowance.
	DefaultLimit = 300 << 20
	// MaxCrashes: a job that failed this many times is parked.
	MaxCrashes = 2

	exitMemory  = 86 // the watchdog: over the allowance
	exitStopped = 87 // the server went away or asked the worker to stop
)

type jobFile struct {
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

type resultFile struct {
	Error string          `json:"error,omitempty"`
	Out   json.RawMessage `json:"out,omitempty"`
	Peak  int64           `json:"peak,omitempty"` // the worker's peak memory, bytes, by its own count
}

// MaybeWorker turns the process into a worker when it was started as one,
// and never returns then. Call it first in main (and in TestMain of
// packages whose tests run picture jobs).
func MaybeWorker() {
	if len(os.Args) == 3 && os.Args[1] == Arg {
		os.Exit(workerMain(os.Args[2]))
	}
}

func workerMain(dir string) int {
	os.WriteFile(filepath.Join(dir, "started"), nil, 0o600)
	stop := func(why string) {
		os.WriteFile(filepath.Join(dir, "stopped"), []byte(why+"\n"), 0o600)
		os.Exit(exitStopped)
	}
	parent := os.Getppid()
	var limit int64
	fmt.Sscan(os.Getenv("BADGER_PICTURE_LIMIT"), &limit)
	go func() {
		for range time.Tick(20 * time.Millisecond) {
			if os.Getppid() != parent {
				stop("the server went away")
			}
			if limit > 0 && selfPeak() > limit {
				os.Exit(exitMemory)
			}
		}
	}()
	go func() {
		<-stopSignal()
		stop("asked to stop")
	}()

	var job jobFile
	data, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil || json.Unmarshal(data, &job) != nil {
		fmt.Fprintln(os.Stderr, "picture worker: no job to read")
		return 1
	}
	op := ops[job.Op]
	if op == nil {
		fmt.Fprintln(os.Stderr, "picture worker: unknown op")
		return 1
	}
	var res resultFile
	out, err := op(job.Args)
	if err != nil {
		res.Error = err.Error()
	} else if res.Out, err = json.Marshal(out); err != nil {
		res.Error = err.Error()
	}
	res.Peak = selfPeak()
	if writeJSON(filepath.Join(dir, "result.json"), res) != nil {
		return 1
	}
	return 0
}

// Info is what the worker says about where it runs (the "ping" op).
type Info struct {
	Cgroup string `json:"cgroup"`  // its own cgroup, "" when unknown
	MemMax int64  `json:"mem_max"` // the kernel's memory cap on it, 0 = none
}

func ping(json.RawMessage) (any, error) {
	var in Info
	in.Cgroup = ownCgroup()
	if in.Cgroup != "" {
		in.MemMax, _ = readInt(filepath.Join("/sys/fs/cgroup", in.Cgroup, "memory.max"))
	}
	return in, nil
}

// ownCgroup is the process's cgroup (v2), "" off Linux.
func ownCgroup() string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

func readInt(p string) (int64, bool) {
	data, err := os.ReadFile(p)
	if err != nil {
		return 0, false
	}
	var v int64
	if _, err := fmt.Sscan(strings.TrimSpace(string(data)), &v); err != nil {
		return 0, false // "max"
	}
	return v, true
}

// --- The server's side ----------------------------------------------------------

// one child at a time on the whole machine, whichever tool asks
var oneChild sync.Mutex

// Mark is what is remembered about a job key that went wrong.
type Mark struct {
	Crashes   int       `json:"crashes"`
	Reason    string    `json:"reason,omitempty"`
	At        time.Time `json:"at"`
	NotBefore time.Time `json:"not_before"`        // no run before this
	Running   bool      `json:"running,omitempty"` // a worker is on it right now
	Told      bool      `json:"told,omitempty"`    // parked, and whoever owns the job was told
	Job       string    `json:"job,omitempty"`     // its folder
}

// Runner starts workers and keeps the marks. The zero value is not usable:
// set Dir.
type Runner struct {
	Dir      string            // marks.json and the job folders live here
	Limit    int64             // the worker's memory allowance, bytes
	Timeout  time.Duration     // a job that takes longer is stopped
	Cooldown time.Duration     // the wait after a failure or a restart
	Now      func() time.Time  // tests replace it
	OnStart  func(*os.Process) // tests: called once the worker runs
	// Stop closes when the server is asked to stop (web.Context().Done()).
	// The worker is told at once, so the stop does not wait for the picture;
	// the job is noted as cut short by the server, not as a failure, and
	// waits after the next start.
	Stop <-chan struct{}

	mu      sync.Mutex
	loaded  bool
	marks   map[string]*Mark
	noScope bool // systemd-run did not work here: plain children from now on
	told    bool
	runs    int
	peak    int64
}

func (r *Runner) limit() int64 {
	if r.Limit > 0 {
		return r.Limit
	}
	return DefaultLimit
}

func (r *Runner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return 10 * time.Minute
}

func (r *Runner) cooldown() time.Duration {
	if r.Cooldown > 0 {
		return r.Cooldown
	}
	return 10 * time.Minute
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Runs is how many workers were started; Peak the last one's peak memory in
// bytes: the worker's own count when it finished, else the system's
// (getrusage) where that can be trusted, else 0.
func (r *Runner) Runs() int   { r.mu.Lock(); defer r.mu.Unlock(); return r.runs }
func (r *Runner) Peak() int64 { r.mu.Lock(); defer r.mu.Unlock(); return r.peak }

func (r *Runner) marksFile() string { return filepath.Join(r.Dir, "marks.json") }

// load reads the marks once. A mark still "running" is from before this
// process: the server stopped inside that job. If the worker noted that it
// was the server that went away (a deploy), that is not the job's fault;
// otherwise it counts as a failure. Either way the job waits.
func (r *Runner) load() {
	if r.loaded {
		return
	}
	r.loaded = true
	r.marks = map[string]*Mark{}
	if data, err := os.ReadFile(r.marksFile()); err == nil {
		json.Unmarshal(data, &r.marks)
	}
	now, changed := r.now(), false
	for key, m := range r.marks {
		switch {
		case m == nil, now.Sub(m.At) > 30*24*time.Hour:
			delete(r.marks, key)
			changed = true
		case m.Running:
			m.Running, m.At, m.NotBefore = false, now, now.Add(r.cooldown())
			if _, err := os.Stat(filepath.Join(m.Job, "stopped")); m.Job != "" && err == nil {
				log.Printf("picture worker: a job was cut short by a restart; it waits %s", r.cooldown())
			} else {
				m.Crashes++
				m.Reason = "The server stopped while the pictures were being made."
				log.Printf("picture worker: the server stopped inside a job (failure %d of %d); it waits %s", m.Crashes, MaxCrashes, r.cooldown())
			}
			m.Job = ""
			changed = true
		}
	}
	os.RemoveAll(filepath.Join(r.Dir, "jobs")) // folders of jobs nobody waits for
	if changed {
		r.save()
	}
}

func (r *Runner) save() {
	os.MkdirAll(r.Dir, 0o700)
	if err := writeJSON(r.marksFile(), r.marks); err != nil {
		log.Printf("picture worker: marks not saved: %v", err)
	}
}

// Mark returns what is known about key (the zero Mark when nothing).
func (r *Runner) Mark(key string) Mark {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load()
	if m := r.marks[key]; m != nil {
		return *m
	}
	return Mark{}
}

// Parked: the job failed MaxCrashes times and does not run again by itself.
func (r *Runner) Parked(key string) bool { return r.Mark(key).Crashes >= MaxCrashes }

// Wait is how long the job must still wait before it may run (0 = now).
func (r *Runner) Wait(key string) time.Duration {
	if d := r.Mark(key).NotBefore.Sub(r.now()); d > 0 {
		return d
	}
	return 0
}

// Tell notes that the owner of a parked job was told (see Mark.Told).
func (r *Runner) Tell(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load()
	if m := r.marks[key]; m != nil && !m.Told {
		m.Told = true
		r.save()
	}
}

// Clear forgets the key: its work is done, or somebody asked again.
func (r *Runner) Clear(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load()
	if _, ok := r.marks[key]; ok {
		delete(r.marks, key)
		r.save()
	}
}

// Crash is a worker that was killed, timed out or broke. Reason is in
// plain words for the person who looks at the job.
type Crash struct {
	Reason string
	Final  bool // that was the last try: the job is parked
}

func (c *Crash) Error() string { return c.Reason }

// ErrBlocked: the job is parked or still waiting; nothing was run.
var ErrBlocked = errors.New("the picture job is not run again for now")

// ErrStopped: the server is stopping; the job was not run, or was cut short
// (then it waits after the next start, and is not counted as a failure).
var ErrStopped = errors.New("the server is stopping")

func (r *Runner) stopping() bool {
	select {
	case <-r.Stop: // a nil channel never fires
		return true
	default:
		return false
	}
}

// OpError is an op that ran and said no (a picture it cannot read, ...).
type OpError struct{ Msg string }

func (e *OpError) Error() string { return e.Msg }

// Run does one job in a worker and fills out with its answer. key names the
// job for the marks ("" = no marks). It waits for its turn: one worker runs
// at a time.
func (r *Runner) Run(key, op string, args, out any) error {
	r.mu.Lock()
	r.load()
	r.mu.Unlock()
	if key != "" && (r.Parked(key) || r.Wait(key) > 0) {
		return ErrBlocked
	}
	oneChild.Lock()
	defer oneChild.Unlock()
	if r.stopping() {
		return ErrStopped
	}

	id := make([]byte, 8)
	rand.Read(id)
	dir := filepath.Join(r.Dir, "jobs", hex.EncodeToString(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &OpError{"no room for the picture job"}
	}
	keep := false // a job the stop cut short keeps its folder and its mark for the next start
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	raw, err := json.Marshal(args)
	if err != nil {
		return &OpError{err.Error()}
	}
	if err := writeJSON(filepath.Join(dir, "job.json"), jobFile{Op: op, Args: raw}); err != nil {
		return &OpError{"no room for the picture job"}
	}
	if key != "" {
		r.mu.Lock()
		m := r.marks[key]
		if m == nil {
			m = &Mark{}
			r.marks[key] = m
		}
		m.Running, m.Job, m.At = true, dir, r.now()
		r.save()
		r.mu.Unlock()
	}

	reason := r.child(dir)
	if reason != "" && r.stopping() {
		// Cut short by the server's stop (the worker was told, or systemd
		// told both). The mark stays "running" with the note beside it: the
		// next start sees a job the server went away from.
		os.WriteFile(filepath.Join(dir, "stopped"), []byte("the server stopped\n"), 0o600)
		keep = key != ""
		log.Printf("picture worker: a job was cut short because the server is stopping")
		return ErrStopped
	}

	var res resultFile
	if reason == "" {
		data, err := os.ReadFile(filepath.Join(dir, "result.json"))
		if err != nil || json.Unmarshal(data, &res) != nil {
			reason = "The picture work ended without an answer."
		}
		if res.Peak > 0 {
			r.mu.Lock()
			r.peak = res.Peak
			r.mu.Unlock()
		}
		log.Printf("picture worker: job done, peak %d MB", r.Peak()>>20)
	}
	var crash *Crash
	if key != "" || reason != "" {
		r.mu.Lock()
		if reason != "" {
			crash = &Crash{Reason: reason}
		}
		if m := r.marks[key]; key != "" && m != nil {
			m.Running, m.Job = false, ""
			if reason != "" {
				m.Crashes++
				m.Reason, m.At, m.NotBefore = reason, r.now(), r.now().Add(r.cooldown())
				crash.Final = m.Crashes >= MaxCrashes
				log.Printf("picture worker: a job failed (failure %d of %d): %s", m.Crashes, MaxCrashes, reason)
			} else {
				delete(r.marks, key) // it works: an earlier failure is over
			}
			r.save()
		} else if reason != "" {
			log.Printf("picture worker: a job failed: %s", reason)
		}
		r.mu.Unlock()
	}
	if crash != nil {
		return crash
	}
	if res.Error != "" {
		return &OpError{res.Error}
	}
	if out != nil {
		if err := json.Unmarshal(res.Out, out); err != nil {
			return &OpError{"the picture work's answer could not be read"}
		}
	}
	return nil
}

// child runs the worker on the job folder and returns "" or why it failed.
func (r *Runner) child(dir string) string {
	exe, err := os.Executable()
	if err != nil {
		return "The picture worker could not be started."
	}
	limit := r.limit()
	for {
		scope := r.scopeHere()
		argv := []string{exe, Arg, dir}
		watch := limit
		if scope {
			argv = append([]string{"systemd-run", "--user", "--scope", "--quiet", "--collect",
				"-p", fmt.Sprintf("MemoryMax=%d", limit), "-p", "MemorySwapMax=0", "-p", "CPUWeight=20", "--"}, argv...)
		} else if room, ok := roomHere(); ok && room < watch {
			// A plain child shares the server's own memory cap: it may only
			// use what is left under it.
			watch = max(room, 64<<20)
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout())
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		// The worker gets none of the server's secrets.
		// Go's own soft limit sits at 70% of the allowance: the rest is room
		// for what Go does not count (file cache, the kernel's share).
		cmd.Env = []string{
			fmt.Sprintf("GOMEMLIMIT=%dMiB", watch*7/10>>20),
			fmt.Sprintf("BADGER_PICTURE_LIMIT=%d", watch),
		}
		for _, k := range []string{"PATH", "HOME", "TMPDIR", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "SystemRoot"} {
			if v := os.Getenv(k); v != "" {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		var stderr tail
		cmd.Stderr = &stderr
		err := cmd.Start()
		if err != nil && !scope {
			cancel()
			log.Printf("picture worker: could not be started: %v", err)
			return "The picture worker could not be started."
		}
		if err == nil {
			if r.OnStart != nil {
				r.OnStart(cmd.Process)
			}
			done := make(chan struct{})
			go func() { // the server stops: tell the worker, and do not wait long for it
				select {
				case <-r.Stop:
					askToStop(cmd.Process)
					select {
					case <-done:
					case <-time.After(2 * time.Second):
						cmd.Process.Kill()
					}
				case <-done:
				}
			}()
			err = cmd.Wait()
			close(done)
		}
		timedOut := ctx.Err() != nil
		cancel()
		if _, serr := os.Stat(filepath.Join(dir, "started")); scope && serr != nil {
			r.mu.Lock()
			r.noScope = true
			r.mu.Unlock()
			log.Printf("picture worker: systemd-run could not start it in its own scope (%s); plain child with a %d MB watchdog from now on", stderr.line(), limit>>20)
			continue
		}
		r.mu.Lock()
		r.runs++
		r.peak = 0
		if cmd.ProcessState != nil {
			r.peak = childPeak(cmd.ProcessState)
		}
		r.mu.Unlock()
		if err == nil {
			return ""
		}
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		switch {
		case timedOut:
			return fmt.Sprintf("The picture work took longer than %d minutes and was stopped.", int(r.timeout().Minutes()))
		case code == exitMemory:
			return fmt.Sprintf("The picture work needed more than its %d MB of memory and was stopped.", watch>>20)
		case code == exitStopped:
			// The worker was told to stop. When systemd stops the service it
			// tells the worker in the same moment as the server: give the
			// server's own stop a moment to show (Run then does not count it).
			select {
			case <-r.Stop:
			case <-time.After(time.Second):
			}
			return "The picture work was stopped half way."
		case code == -1: // killed by a signal: on the server that is the kernel's memory cap
			return fmt.Sprintf("The picture work was killed (most likely it needed more than its %d MB of memory).", limit>>20)
		}
		if l := stderr.line(); l != "" {
			log.Printf("picture worker: it said: %s", l)
		}
		return "The picture work broke off."
	}
}

// scopeHere: can the worker run in its own systemd scope? Needs Linux,
// systemd-run and the user's own systemd (lingering) to talk to.
// BADGER_PICTURE_SCOPE=off turns it off.
func (r *Runner) scopeHere() bool {
	r.mu.Lock()
	no := r.noScope
	r.mu.Unlock()
	if no || runtime.GOOS != "linux" || os.Getenv("BADGER_PICTURE_SCOPE") == "off" {
		return false
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(rt, "systemd", "private")); err != nil {
		return false
	}
	_, err := exec.LookPath("systemd-run")
	return err == nil
}

// roomHere is the memory left under the server's own cgroup cap.
func roomHere() (int64, bool) {
	cg := ownCgroup()
	if cg == "" {
		return 0, false
	}
	top, ok1 := readInt(filepath.Join("/sys/fs/cgroup", cg, "memory.max"))
	cur, ok2 := readInt(filepath.Join("/sys/fs/cgroup", cg, "memory.current"))
	if !ok1 || !ok2 {
		return 0, false
	}
	return top - cur - 32<<20, true
}

// Probe runs an empty job and logs where the worker runs, once per start:
// the line to look for after a deploy.
func (r *Runner) Probe() {
	var in Info
	if err := r.Run("", "ping", struct{}{}, &in); err != nil {
		log.Printf("picture worker: the test job failed: %v", err)
		return
	}
	own := ownCgroup()
	switch {
	case in.Cgroup != "" && in.Cgroup != own && in.MemMax > 0:
		log.Printf("picture worker: runs in its own systemd scope, the kernel caps it at %d MB", in.MemMax>>20)
	case in.Cgroup != "" && in.Cgroup != own:
		log.Printf("picture worker: runs in its own systemd scope but WITHOUT a kernel memory cap; the %d MB watchdog still applies", r.limit()>>20)
	default:
		log.Printf("picture worker: no systemd scope here; plain child with a %d MB watchdog, inside the server's own memory cap", r.limit()>>20)
	}
}

// tail keeps the last bytes written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(p), nil
}

// line is the first line that says something.
func (t *tail) line() string {
	for _, l := range bytes.Split(t.b, []byte("\n")) {
		if s := strings.TrimSpace(string(l)); s != "" {
			if len(s) > 200 {
				s = s[:200]
			}
			return s
		}
	}
	return ""
}

func writeJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
