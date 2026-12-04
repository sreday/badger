package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write puts a file under dir, making its folders.
func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// goodData is a small data folder with a file of every tool, as a server
// leaves it: made by a real start-up, plus records and pictures on top.
func goodData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := newServer(Config{DataDir: dir, LumaAPIKey: "k", AdminPassword: "pw"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "sponsors.json", `[{"token":"tok1","name":"Acme","event_id":"evt-1","pin":"1234"}]`)
	write(t, dir, "events/evt-1/leads.jsonl", `{"scan_id":"a","sponsor":"tok1"}`+"\n"+`{"scan_id":"b","sponsor":"tok1"}`+"\n")
	write(t, dir, "checkins/evt-1.csv", "id,name\n1,Jane Doe\n")
	write(t, dir, "faces/jane.jpg", "not really a picture")
	write(t, dir, "snoop/calls/c1.json", `{"id":"c1"}`)
	write(t, dir, "snap/threads.json", `[]`)
	write(t, dir, "snore/state.json", `{}`)
	write(t, dir, "snore/photos/p1.png", "png")
	write(t, dir, "snort/state.json", `{}`)
	write(t, dir, "snort/speakers/upload", strings.Repeat("x", bigFile+1)) // large, no ending: with the pictures
	return dir
}

// snapshot: every file under dir with its size and time, to prove a check
// changed nothing.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(dir, p)
		b.WriteString(rel + " " + info.Mode().String() + " ")
		if !info.IsDir() {
			data, _ := os.ReadFile(p)
			b.Write(data)
			b.WriteString(info.ModTime().String())
		}
		b.WriteString("\n")
		return nil
	})
	return b.String()
}

func TestCheckDataGood(t *testing.T) {
	dir := goodData(t)
	before := snapshot(t, dir)
	var out bytes.Buffer
	if err := checkData(dir, &out, false); err != nil {
		t.Fatalf("a good folder failed: %v\n%s", err, out.String())
	}
	if snapshot(t, dir) != before {
		t.Error("the check changed the folder it was given")
	}
	got := out.String()
	for _, want := range []string{
		"check-data snout: files=4 records=3 pictures=1 json=1 jsonl=1 lines=2 csv=0 rows=0 ok",
		"check-data snug: files=1 records=1 pictures=0 json=0 jsonl=0 lines=0 csv=1 rows=2 ok",
		"check-data snort: ",
		"pictures=1 json=1", // Snort: the large upload counts as a picture
		"check-data: every file parses and every tool loads",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, tool := range checkTools[:8] {
		if !strings.Contains(got, "check-data "+tool+": ") {
			t.Errorf("no line for %s:\n%s", tool, got)
		}
	}
	if strings.Contains(got, "Jane") || strings.Contains(got, "Acme") || strings.Contains(got, "evt-1") {
		t.Errorf("the lines carry more than counts:\n%s", got)
	}
}

// The incident this is for: a file that does not parse. Start-up reads
// Snore's state as "none yet" and comes up empty; the check must not.
func TestCheckDataCorruptFile(t *testing.T) {
	for _, tc := range []struct{ name, rel, content, tool, kind string }{
		{"a forgiving tool's state cut short", "snore/state.json", `{"cards":{"x":[`, "snore", "snore/*.json"},
		{"an empty json file", "snitch/people.json", "", "snitch", "snitch/*.json"},
		{"a call that does not parse", "snoop/calls/c1.json", `{"id":`, "snoop", "snoop/calls/*.json"},
		{"a bad line in the middle of the leads", "events/evt-1/leads.jsonl", `{"scan_id":"a"}` + "\n" + `{"scan_` + "\n" + `{"scan_id":"c"}` + "\n", "snout", "events/evt-1/*.jsonl"},
		{"a check-in sheet with a broken quote", "checkins/evt-1.csv", "id,name\n1,\"Jane\n", "snug", "checkins/*.csv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := goodData(t)
			write(t, dir, tc.rel, tc.content)
			before := snapshot(t, dir)
			var out bytes.Buffer
			if err := checkData(dir, &out, false); err == nil {
				t.Fatalf("passed:\n%s", out.String())
			}
			got := out.String()
			if !strings.Contains(got, "check-data "+tc.tool+": ") || !strings.Contains(got, "FAILED bad=1") ||
				!strings.Contains(got, "1 of "+tc.kind) {
				t.Errorf("the failure does not name %s and %s:\n%s", tc.tool, tc.kind, got)
			}
			if strings.Contains(got, filepath.Base(tc.rel)) {
				t.Errorf("the file's name is printed without --names:\n%s", got)
			}
			if snapshot(t, dir) != before {
				t.Error("the check changed the folder it was given")
			}
			out.Reset()
			checkData(dir, &out, true)
			if !strings.Contains(out.String(), tc.rel) {
				t.Errorf("--names does not print %s:\n%s", tc.rel, out.String())
			}
		})
	}
}

// A last line cut short by a crash is skipped at start-up; it is counted,
// not failed.
func TestCheckDataCutLastLine(t *testing.T) {
	dir := goodData(t)
	write(t, dir, "events/evt-1/leads.jsonl", `{"scan_id":"a","sponsor":"tok1"}`+"\n"+`{"scan_id":"b","spo`)
	var out bytes.Buffer
	if err := checkData(dir, &out, false); err != nil {
		t.Fatalf("failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "lines=1 csv=0 rows=0 cut_last_lines=1 ok") {
		t.Errorf("got:\n%s", out.String())
	}
}

// A store that start-up itself refuses is reported under its tool.
func TestCheckDataLoadError(t *testing.T) {
	dir := goodData(t)
	write(t, dir, "sponsors.json", `{"not":"a list"}`) // parses, but is not what Snout stores
	var out bytes.Buffer
	if err := checkData(dir, &out, false); err == nil {
		t.Fatalf("passed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "check-data snout: does not load: ") {
		t.Errorf("got:\n%s", out.String())
	}
}

func TestCheckDataNoFolder(t *testing.T) {
	var out bytes.Buffer
	if err := checkData(filepath.Join(t.TempDir(), "none"), &out, false); err == nil {
		t.Fatal("a missing folder passed")
	}
}

func TestToolOfAndPictures(t *testing.T) {
	for rel, want := range map[string]string{
		"sponsors.json": "snout", "secret": "snout", "events/evt-1/leads.jsonl": "snout", "faces/a.jpg": "snout",
		"checkins/scans/e.csv": "snug", "sniff_sessions.json": "sniff", "sniff_link_key": "sniff",
		"snoop/calls/x.json": "snoop", "snap/token": "snap", "snitch/log/w.jsonl": "snitch",
		"snore/photos/a.png": "snore", "snort/speakers/x": "snort", "stray.txt": "other",
	} {
		if got := toolOf(rel); got != want {
			t.Errorf("toolOf(%q) = %q, want %q", rel, got, want)
		}
	}
	for _, tc := range []struct {
		name string
		size int64
		want bool
	}{
		{"a.JPG", 10, true}, {"logo.svg", 10, true}, {"state.json", 20 << 20, false}, {"notes.txt", 1 << 20, false},
		{"token", 49, false}, {"upload", bigFile, false}, {"upload", bigFile + 1, true}, {"x.json.tmp", 10, false},
	} {
		if got := isPicture(tc.name, tc.size); got != tc.want {
			t.Errorf("isPicture(%q, %d) = %v, want %v", tc.name, tc.size, got, tc.want)
		}
	}
}
