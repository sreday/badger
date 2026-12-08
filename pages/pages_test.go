package pages

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestHandler(t *testing.T) {
	dir := t.TempDir()
	const secret = "abc123xyz0"
	os.MkdirAll(filepath.Join(dir, secret), 0o755)
	os.WriteFile(filepath.Join(dir, secret, "index.html"), []byte("<!DOCTYPE html><p>hello</p>"), 0o644)
	os.WriteFile(filepath.Join(dir, secret, "pic.jpg"), []byte("jpeg"), 0o644)
	os.WriteFile(filepath.Join(dir, secret, ".hidden.html"), []byte("no"), 0o644)
	os.WriteFile(filepath.Join(dir, "outside.html"), []byte("no"), 0o644)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /p/{secret}/{file...}", Handler(dir))
	mux.HandleFunc("GET /p/{secret}", Redirect)

	cases := []struct {
		path string
		code int
		ct   string
	}{
		{"/p/" + secret + "/", 200, "text/html; charset=utf-8"},
		{"/p/" + secret + "/index.html", 200, "text/html; charset=utf-8"},
		{"/p/" + secret + "/pic.jpg", 200, "image/jpeg"},
		{"/p/" + secret, 301, ""},
		{"/p/" + secret + "/.hidden.html", 404, ""},
		{"/p/" + secret + "/missing.html", 404, ""},
		{"/p/" + secret + "/sub/index.html", 404, ""},
		{"/p/" + secret + "/../outside.html", 404, ""},
		{"/p/wrongsecre/", 404, ""},
		{"/p/ABC123XYZ0/", 404, ""},
		{"/p/short/", 404, ""},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", c.path, nil))
		if rec.Code != c.code && !(c.code == 404 && rec.Code >= 300 && rec.Code < 400) {
			t.Errorf("%s: got %d, want %d", c.path, rec.Code, c.code)
		}
		if c.ct != "" && rec.Header().Get("Content-Type") != c.ct {
			t.Errorf("%s: content type %q", c.path, rec.Header().Get("Content-Type"))
		}
	}
}

func TestValidSecret(t *testing.T) {
	for s, want := range map[string]bool{"abc123xyz0": true, "abc123xyz": false, "abc123xyz01": false, "abc-23xyz0": false, "ABC123XYZ0": false} {
		if ValidSecret(s) != want {
			t.Errorf("%q: got %v", s, !want)
		}
	}
}
