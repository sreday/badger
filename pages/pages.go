// Package pages serves hand-made private pages: a folder of static files on
// the server, reached at /p/<secret>/ where the secret is 10 lowercase letters
// or digits. The pages themselves never live in this repo: they are copied
// into DATA_DIR/pages/<secret>/ on the server. A wrong or unknown secret is a
// plain 404, the same as a missing file, so nothing can be guessed from it.
package pages

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// SecretLen is the length of a page's secret.
const SecretLen = 10

// ValidSecret: exactly SecretLen characters, a-z or 0-9.
func ValidSecret(s string) bool {
	if len(s) != SecretLen {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// validFile: one plain file name, no folders, no hidden files.
func validFile(f string) bool {
	if f == "" || strings.HasPrefix(f, ".") || strings.ContainsAny(f, `/\`) {
		return false
	}
	return true
}

var types = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".json": "application/json",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
	".gif":  "image/gif",
}

// Handler serves GET /p/{secret}/{file...} from dir/<secret>/<file>.
// An empty file name means index.html. The page is never cached, so an
// update shows on the next load.
func Handler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, file := r.PathValue("secret"), r.PathValue("file")
		if file == "" {
			file = "index.html"
		}
		ext := strings.ToLower(filepath.Ext(file))
		ct, ok := types[ext]
		if !ValidSecret(secret) || !validFile(file) || !ok {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(dir, secret, file))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		if file == "index.html" { // a page load: noted in the page's .visits.log (visits.go)
			logVisit(filepath.Join(dir, secret), r, visitor(w, r, secret), "open", 0)
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, file, fi.ModTime(), f)
	}
}

// Redirect sends /p/<secret> to /p/<secret>/ so relative file names work.
func Redirect(w http.ResponseWriter, r *http.Request) {
	secret := r.PathValue("secret")
	if !ValidSecret(secret) {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/p/"+secret+"/", http.StatusMovedPermanently)
}
