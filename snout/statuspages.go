package main

// The sites' organiser pages (sreday.com/status/ and its sisters) live here,
// behind the admin sign-in. They name people, so they are not published on
// the open sites: each site's home build sends its finished page to
//
//	PUT /status/push/<brand>     header X-Status-Key: <STATUS_PUSH_KEY>
//
// and leaves only a signpost at <site>/status/ that leads to
//
//	GET /status/<brand>          behind the admin sign-in
//
// A page is kept as <data>/status/<brand>.html and replaced whole by the next
// build. Without STATUS_PUSH_KEY in the server's settings the push address
// answers 404 and nothing can be stored.

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
)

// statusPageMax: a page is a few hundred KB; this is a wall, not a target.
const statusPageMax = 6 << 20

// statusBrands are the sites that have such a page, in the order of the door.
var statusBrands = []string{"sreday", "llmday", "platformday"}

func statusBrand(v string) string {
	for _, b := range statusBrands {
		if v == b {
			return b
		}
	}
	return ""
}

func (s *Server) statusPath(brand string) string {
	return filepath.Join(s.cfg.DataDir, "status", brand+".html")
}

// handleStatusPush stores a site's page. The key is the only way in: no
// sign-in, since the sender is a build.
func (s *Server) handleStatusPush(w http.ResponseWriter, r *http.Request) {
	key := s.cfg.StatusPushKey
	if key == "" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Status-Key")), []byte(key)) != 1 {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	brand := statusBrand(r.PathValue("brand"))
	if brand == "" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, statusPageMax))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "Too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	// A build that broke half-way must not replace a good page with nothing.
	head := body
	if len(head) > 4096 {
		head = head[:4096]
	}
	if !bytes.Contains(bytes.ToLower(head), []byte("<html")) {
		http.Error(w, "Not a page", http.StatusBadRequest)
		return
	}
	path := s.statusPath(brand)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Printf("status page %s: %v", brand, err)
		http.Error(w, "Not stored", http.StatusInternalServerError)
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		log.Printf("status page %s: %v", brand, err)
		http.Error(w, "Not stored", http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("status page %s: %v", brand, err)
		http.Error(w, "Not stored", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleStatusPage shows a site's page as its build sent it.
func (s *Server) handleStatusPage(w http.ResponseWriter, r *http.Request) {
	brand := statusBrand(r.PathValue("brand"))
	if brand == "" {
		http.NotFound(w, r)
		return
	}
	page, err := os.ReadFile(s.statusPath(brand))
	if err != nil {
		http.Error(w, "No page for "+brand+" yet: it arrives with the site's next build.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(page)
}

// handleStatusIndex is /status/: on to the first site that has a page (each
// page links its sisters).
func (s *Server) handleStatusIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	for _, b := range statusBrands {
		if _, err := os.Stat(s.statusPath(b)); err == nil {
			http.Redirect(w, r, "/status/"+b, http.StatusFound)
			return
		}
	}
	http.Error(w, "No status page yet: one arrives with each site's next build.", http.StatusNotFound)
}
