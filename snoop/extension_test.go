package snoop

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The extension's caption reader, run against saved, invented Meet pages
// (testdata/captions_test.js). It needs a JavaScript runtime and no
// packages: node, which GitHub's runners have, or macOS's own jsc. On
// GitHub a missing runtime fails the test, so it can't stop running
// unnoticed; on a laptop without one it is skipped.
func TestExtensionReadsCaptions(t *testing.T) {
	args := []string{"testdata/captions_test.js", "extension/captions.js", "testdata"}
	bin, err := exec.LookPath("node")
	if err != nil {
		const jsc = "/System/Library/Frameworks/JavaScriptCore.framework/Versions/Current/Helpers/jsc"
		if _, statErr := os.Stat(jsc); statErr == nil {
			bin, err = jsc, nil
			args = append([]string{args[0], "--"}, args[1:]...)
		}
	}
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") != "" {
			t.Fatal("no node on the runner: the extension's caption test can't run")
		}
		t.Skip("no node or jsc here: the extension's caption test runs on GitHub")
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "captions ok") {
		t.Fatalf("%s %s: %v\n%s", bin, strings.Join(args, " "), err, out)
	}
}

// The page script loads the caption reader first, and the zip carries it.
func TestExtensionManifest(t *testing.T) {
	data, err := extensionFS.ReadFile("extension/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ContentScripts []struct {
			JS []string `json:"js"`
		} `json:"content_scripts"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.ContentScripts) != 1 || strings.Join(m.ContentScripts[0].JS, ",") != "captions.js,content.js" {
		t.Fatalf("content scripts: %+v", m.ContentScripts)
	}
	for _, f := range m.ContentScripts[0].JS {
		if _, err := extensionFS.ReadFile("extension/" + f); err != nil {
			t.Errorf("%s is not in the extension: %v", f, err)
		}
	}
}
