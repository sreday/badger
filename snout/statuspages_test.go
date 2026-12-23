package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The sites' organiser pages: only a build with the key can store one, only
// the admin sign-in can read one.
func TestStatusPages(t *testing.T) {
	l := newLifecycleServer(t, false)
	base := l.ts.URL
	page := "<!DOCTYPE html>\n<html><head><title>Status</title></head><body><h2>No-shows</h2><p>Ada Lovelace</p></body></html>"

	do := func(method, path, key, user, pass string, body io.Reader) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			req.Header.Set("X-Status-Key", key)
		}
		if pass != "" {
			req.SetBasicAuth(user, pass)
		}
		// no redirects followed: the tests read each answer as it is
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	stored := func(brand string) bool {
		_, err := os.Stat(filepath.Join(l.srv.cfg.DataDir, "status", brand+".html"))
		return err == nil
	}

	// No key in the settings: the push address does not exist.
	if code, _, _ := do("PUT", "/status/push/sreday", "anything", "", "", strings.NewReader(page)); code != http.StatusNotFound || stored("sreday") {
		t.Fatalf("push without a key in the settings = %d, stored %v; want 404 and nothing kept", code, stored("sreday"))
	}

	l.srv.cfg.StatusPushKey = "made-up-key-for-this-test"
	for name, key := range map[string]string{"no key": "", "wrong key": "made-up-key-for-this-tesT", "longer key": "made-up-key-for-this-test1"} {
		if code, _, _ := do("PUT", "/status/push/sreday", key, "", "", strings.NewReader(page)); code != http.StatusForbidden || stored("sreday") {
			t.Errorf("push with %s = %d, stored %v; want 403 and nothing kept", name, code, stored("sreday"))
		}
	}
	// The admin sign-in is not the builds' key.
	if code, _, _ := do("PUT", "/status/push/sreday", "", "x", "pw", strings.NewReader(page)); code != http.StatusForbidden {
		t.Errorf("push with the admin sign-in and no key = %d, want 403", code)
	}
	for _, brand := range []string{"pec", "SREDAY", "sreday.html", "..", "sreday%2F..%2Fsecret"} {
		if code, _, _ := do("PUT", "/status/push/"+brand, l.srv.cfg.StatusPushKey, "", "", strings.NewReader(page)); code == http.StatusNoContent {
			t.Errorf("push for brand %q was taken", brand)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(l.srv.cfg.DataDir, "status")); len(entries) != 0 {
		t.Fatalf("%d files kept after refused pushes", len(entries))
	}
	big := bytes.Repeat([]byte("x"), statusPageMax+1)
	copy(big, "<html>")
	if code, _, _ := do("PUT", "/status/push/sreday", l.srv.cfg.StatusPushKey, "", "", bytes.NewReader(big)); code != http.StatusRequestEntityTooLarge || stored("sreday") {
		t.Errorf("too big a page = %d, stored %v; want 413 and nothing kept", code, stored("sreday"))
	}
	if code, _, _ := do("PUT", "/status/push/sreday", l.srv.cfg.StatusPushKey, "", "", strings.NewReader("build failed")); code != http.StatusBadRequest || stored("sreday") {
		t.Errorf("something that is no page = %d, stored %v; want 400 and nothing kept", code, stored("sreday"))
	}
	if code, _, _ := do("POST", "/status/push/sreday", l.srv.cfg.StatusPushKey, "", "", strings.NewReader(page)); code == http.StatusNoContent || stored("sreday") {
		t.Errorf("POST was taken (%d)", code)
	}

	// Before any page: the door says so, behind the sign-in.
	if code, _, _ := do("GET", "/status/", "", "x", "pw", nil); code != http.StatusNotFound {
		t.Errorf("/status/ with no page yet = %d, want 404", code)
	}

	// The round trip.
	if code, body, _ := do("PUT", "/status/push/llmday", l.srv.cfg.StatusPushKey, "", "", strings.NewReader(page)); code != http.StatusNoContent || body != "" {
		t.Fatalf("push = %d %q, want 204", code, body)
	}
	for _, path := range []string{"/status/llmday", "/status/", "/status", "/status/sreday"} {
		code, body, h := do("GET", path, "", "", "", nil)
		if path == "/status" { // one hop to /status/, which asks for the sign-in
			if code != http.StatusMovedPermanently && code != http.StatusFound && code != http.StatusPermanentRedirect && code != http.StatusTemporaryRedirect {
				t.Errorf("GET /status without a sign-in = %d, want a redirect to /status/", code)
			}
			continue
		}
		if code != http.StatusUnauthorized || strings.Contains(body, "Lovelace") || h.Get("WWW-Authenticate") == "" {
			t.Errorf("GET %s without a sign-in = %d (names shown: %v), want 401", path, code, strings.Contains(body, "Lovelace"))
		}
	}
	if code, body, _ := do("GET", "/status/llmday", l.srv.cfg.StatusPushKey, "", "", nil); code != http.StatusUnauthorized || strings.Contains(body, "Lovelace") {
		t.Errorf("the builds' key opened the page (%d)", code)
	}
	if code, body, _ := do("GET", "/status/llmday", "", "x", "wrong", nil); code != http.StatusUnauthorized || strings.Contains(body, "Lovelace") {
		t.Errorf("a wrong password opened the page (%d)", code)
	}
	code, body, h := do("GET", "/status/llmday", "", "x", "pw", nil)
	if code != http.StatusOK || body != page {
		t.Fatalf("page behind the sign-in = %d, %d bytes; want the page as sent", code, len(body))
	}
	if h.Get("Cache-Control") != "no-store" || !strings.Contains(h.Get("X-Robots-Tag"), "noindex") || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Errorf("headers: Cache-Control %q, X-Robots-Tag %q, Content-Type %q", h.Get("Cache-Control"), h.Get("X-Robots-Tag"), h.Get("Content-Type"))
	}
	if code, _, _ := do("GET", "/status/sreday", "", "x", "pw", nil); code != http.StatusNotFound {
		t.Errorf("a brand with no page yet = %d, want 404", code)
	}
	if code, _, _ := do("GET", "/status/pec", "", "x", "pw", nil); code != http.StatusNotFound {
		t.Errorf("an unknown brand = %d, want 404", code)
	}
	// /status/ leads to the first site that has a page.
	if code, _, h := do("GET", "/status/", "", "x", "pw", nil); code != http.StatusFound || h.Get("Location") != "/status/llmday" {
		t.Errorf("/status/ = %d to %q, want 302 to /status/llmday", code, h.Get("Location"))
	}
	if code, _, _ := do("PUT", "/status/push/sreday", l.srv.cfg.StatusPushKey, "", "", strings.NewReader(page)); code != http.StatusNoContent {
		t.Fatalf("second push = %d", code)
	}
	if code, _, h := do("GET", "/status/", "", "x", "pw", nil); code != http.StatusFound || h.Get("Location") != "/status/sreday" {
		t.Errorf("/status/ = %d to %q, want 302 to /status/sreday", code, h.Get("Location"))
	}
	// A new build replaces the page whole; nothing half-written is left behind.
	next := strings.Replace(page, "Ada Lovelace", "Grace Hopper", 1)
	if code, _, _ := do("PUT", "/status/push/llmday", l.srv.cfg.StatusPushKey, "", "", strings.NewReader(next)); code != http.StatusNoContent {
		t.Fatalf("replacing push = %d", code)
	}
	if _, body, _ := do("GET", "/status/llmday", "", "x", "pw", nil); body != next {
		t.Errorf("the page was not replaced")
	}
	entries, _ := os.ReadDir(filepath.Join(l.srv.cfg.DataDir, "status"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left behind: %s", e.Name())
		}
	}
	if len(entries) != 2 {
		t.Errorf("%d files kept, want 2", len(entries))
	}
}
