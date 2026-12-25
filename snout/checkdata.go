package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// snout --check-data <dir> [--names]
//
// Answers one question without starting anything: would every tool come up
// on this data folder? It is run on a backup that was just unpacked (the
// weekly restore drill, tools/server/restore-drill.sh) and on the live data
// with the new build, before a deploy restarts the service (tools/deploy.sh).
//
// Two steps:
//  1. Read every record file in <dir> strictly: each .json must parse, each
//     line of a .jsonl, each .csv. Start-up itself is forgiving here (several
//     tools read a file that does not parse as "no file yet" and come up
//     empty), which is exactly what a damaged backup must not get away with.
//  2. Load every tool's store the way start-up does (newServer), on a
//     private copy of the record files. Start-up writes: it makes missing
//     folders and keys and runs one-time clean-ups. On a copy none of that
//     reaches <dir>, so the folder given is only ever read, and the check is
//     safe next to a running server. Pictures are counted, not copied (no
//     tool opens one while loading).
//
// No listener, no background loop (nothing is Started), no network (the
// settings are dropped and every outgoing request is refused). It prints
// one line per tool with counts only, and ends non-zero when a file does
// not parse or a tool does not load. File names are left out unless --names
// is given: the deploy's log is public.

// checkTools is the order of the lines; "other" is what belongs to no tool.
var checkTools = []string{"snout", "snug", "sniff", "snoop", "snap", "snitch", "snore", "snort", "snuffle", "other"}

// toolOf says whose file a path under the data folder is.
func toolOf(rel string) string {
	top, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	switch top {
	case "snoop", "snap", "snitch", "snore", "snort", "snuffle":
		return top
	case "checkins":
		return "snug"
	case "events", "faces", "sponsors.json", "secret", "status":
		return "snout"
	}
	if strings.HasPrefix(top, "sniff_") {
		return "sniff"
	}
	return "other"
}

// bigFile: above this a file that is not a record is kept with the pictures.
const bigFile = 512 << 10

// isPicture is the split the nightly backup makes (tools/server/backup.sh
// has the same rule): pictures by their ending, plus any other large file
// that is not a record. Everything else is a record.
func isPicture(name string, size int64) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".ico", ".svg", ".avif", ".bmp", ".tif", ".tiff", ".heic":
		return true
	case ".json", ".jsonl", ".csv", ".txt", ".md":
		return false
	}
	return size > bigFile
}

type toolCount struct {
	files, records, pictures int
	json, jsonl, lines       int
	csv, rows                int
	torn                     int            // .jsonl files whose last line was cut (start-up skips it too)
	bad                      map[string]int // "snoop/calls/*.json" -> files that do not parse
	names                    []string       // the files themselves, for --names
	loadErr                  string
}

// readRecord checks one record file; rows is its lines or rows.
func readRecord(path, ext string) (rows int, torn bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false, errors.New("cannot be read")
	}
	switch ext {
	case ".json":
		if len(bytes.TrimSpace(data)) == 0 {
			return 0, false, errors.New("is empty")
		}
		if !json.Valid(data) {
			return 0, false, errors.New("does not parse")
		}
	case ".jsonl":
		lines := bytes.Split(data, []byte("\n"))
		for i, line := range lines {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if json.Valid(line) {
				rows++
				continue
			}
			if i == len(lines)-1 { // no newline after it: a write cut short
				torn = true
				continue
			}
			return rows, false, fmt.Errorf("line %d does not parse", i+1)
		}
	case ".csv":
		r := csv.NewReader(bytes.NewReader(data))
		r.FieldsPerRecord = -1
		all, err := r.ReadAll()
		if err != nil {
			return 0, false, errors.New("does not parse")
		}
		rows = len(all)
	}
	return rows, torn, nil
}

// scanData is step 1: it reads, and only reads, everything under dir.
func scanData(dir string) (map[string]*toolCount, error) {
	counts := map[string]*toolCount{}
	for _, t := range checkTools {
		counts[t] = &toolCount{bad: map[string]int{}}
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		info, err := d.Info()
		if err != nil {
			return nil // gone since the listing: a running server replaces its files
		}
		c := counts[toolOf(rel)]
		c.files++
		if isPicture(rel, info.Size()) {
			c.pictures++
			return nil
		}
		c.records++
		ext := strings.ToLower(filepath.Ext(rel))
		rows, torn, bad := readRecord(path, ext)
		if bad != nil {
			// A running server may be in the middle of writing it: look once more.
			time.Sleep(200 * time.Millisecond)
			if _, gone := os.Stat(path); gone != nil {
				c.files--
				c.records--
				return nil
			}
			rows, torn, bad = readRecord(path, ext)
		}
		if bad != nil {
			c.bad[filepath.ToSlash(filepath.Join(filepath.Dir(rel), "*"+ext))]++
			c.names = append(c.names, filepath.ToSlash(rel)+" "+bad.Error())
			return nil
		}
		switch ext {
		case ".json":
			c.json++
		case ".jsonl":
			c.jsonl++
			c.lines += rows
			if torn {
				c.torn++
			}
		case ".csv":
			c.csv++
			c.rows += rows
		}
		return nil
	})
	return counts, err
}

// copyRecords makes the private copy for step 2: the folders and every file
// that is not a picture.
func copyRecords(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || isPicture(rel, info.Size()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
}

// dirFile: a file of the working copy, as start-up errors name it.
var dirFile = regexp.MustCompile(`<dir>/[^\s:]+:?`)

// loadTool names the tool a start-up error belongs to (newServer's own words).
func loadTool(err error) string {
	msg := err.Error()
	for _, t := range []string{"Sniff", "Snug", "Snoop", "Snap", "Snitch", "Snore", "Snort", "Snuffle"} {
		if strings.Contains(msg, "starting "+t) || strings.Contains(msg, "opening "+t) {
			return strings.ToLower(t)
		}
	}
	return "snout"
}

// checkData runs both steps on dir and writes the lines to out. The error
// is nil only when every file parses and every tool loads.
func checkData(dir string, out io.Writer, names bool) error {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		fmt.Fprintf(out, "check-data FAILED: %s is not a folder\n", dir)
		return errors.New("no data folder")
	}
	counts, err := scanData(dir)
	if err != nil {
		fmt.Fprintf(out, "check-data FAILED: the folder cannot be read: %v\n", err)
		return err
	}

	// Step 2, on a copy.
	tmp, err := os.MkdirTemp("", "badger-check-")
	if err != nil {
		fmt.Fprintf(out, "check-data FAILED: no room for the working copy: %v\n", err)
		return err
	}
	defer os.RemoveAll(tmp)
	loadErr := copyRecords(dir, tmp)
	if loadErr == nil {
		quiet := log.Writer()
		log.SetOutput(io.Discard) // start-up lines may carry names
		_, loadErr = newServer(Config{DataDir: tmp})
		log.SetOutput(quiet)
	}
	if loadErr != nil {
		msg := filepath.ToSlash(strings.ReplaceAll(loadErr.Error(), tmp, "<dir>")) // Windows: "<dir>\snoop\calls\x.json" would slip past dirFile and print the file's name
		if !names { // "<dir>/snoop/calls/<id>.json: ..." becomes "<dir>/snoop/calls/*.json: ..."
			msg = dirFile.ReplaceAllStringFunc(msg, func(p string) string {
				p = strings.TrimSuffix(p, ":")
				return filepath.ToSlash(filepath.Join(filepath.Dir(p), "*"+filepath.Ext(p))) + ":"
			})
		}
		counts[loadTool(loadErr)].loadErr = msg
	}

	failed := 0
	for _, t := range checkTools {
		c := counts[t]
		if t == "other" && c.files == 0 {
			continue
		}
		line := fmt.Sprintf("check-data %s: files=%d records=%d pictures=%d json=%d jsonl=%d lines=%d csv=%d rows=%d",
			t, c.files, c.records, c.pictures, c.json, c.jsonl, c.lines, c.csv, c.rows)
		if c.torn > 0 {
			line += fmt.Sprintf(" cut_last_lines=%d", c.torn)
		}
		if len(c.bad) == 0 && c.loadErr == "" {
			fmt.Fprintln(out, line+" ok")
			continue
		}
		failed++
		n := 0
		for _, k := range c.bad {
			n += k
		}
		fmt.Fprintf(out, "%s FAILED bad=%d\n", line, n)
		kinds := make([]string, 0, len(c.bad))
		for k := range c.bad {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		for _, k := range kinds {
			fmt.Fprintf(out, "check-data %s: %d of %s unreadable or not parsing\n", t, c.bad[k], k)
		}
		if names {
			for _, f := range c.names {
				fmt.Fprintf(out, "check-data %s: %s\n", t, f)
			}
		}
		if c.loadErr != "" {
			fmt.Fprintf(out, "check-data %s: does not load: %s\n", t, c.loadErr)
		}
	}
	if failed > 0 {
		fmt.Fprintf(out, "check-data FAILED: %d of the tools above would not start right on this data\n", failed)
		return errors.New("data check failed")
	}
	fmt.Fprintln(out, "check-data: every file parses and every tool loads")
	return nil
}

// refuse is the network in check mode: there is none.
type refuse struct{ tried *atomic.Int64 }

func (r refuse) RoundTrip(*http.Request) (*http.Response, error) {
	r.tried.Add(1)
	return nil, errors.New("check-data makes no requests")
}

// checkDataMain is `snout --check-data <dir> [--names]`; the result is the
// exit code.
func checkDataMain(args []string) int {
	dir, names := "", false
	for _, a := range args {
		switch {
		case a == "--names":
			names = true
		case dir == "" && !strings.HasPrefix(a, "-"):
			dir = a
		default:
			fmt.Fprintln(os.Stderr, "usage: snout --check-data <data folder> [--names]")
			return 2
		}
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "usage: snout --check-data <data folder> [--names]")
		return 2
	}
	// No settings (so no tool is connected to anything) and no way out.
	keep := map[string]string{}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "GOMEMLIMIT"} {
		if v, ok := os.LookupEnv(k); ok {
			keep[k] = v
		}
	}
	os.Clearenv()
	for k, v := range keep {
		os.Setenv(k, v)
	}
	var tried atomic.Int64
	http.DefaultTransport = refuse{&tried}
	if keep["GOMEMLIMIT"] == "" {
		debug.SetMemoryLimit(200 << 20) // it runs next to the live server on a 1 GB machine
	}
	err := checkData(dir, os.Stdout, names)
	if n := tried.Load(); n > 0 {
		fmt.Printf("check-data: %d outgoing requests were refused (loading should make none)\n", n)
	}
	if err != nil {
		return 1
	}
	return 0
}
