package pages

// Visits: who used a private page. Every load of a page's index.html and every
// change to its live notes adds one line to .visits.log next to the page's
// files: the time, what happened, a browser tag, the address and the browser's
// own description of itself. The browser tag is a random id kept in a cookie
// that only this page's path sees, so the lines of one browser can be told
// apart from another's. The log stays on the server: like every dot file it is
// never served.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sreday/badger/web"
)

const (
	visitsLog   = ".visits.log"
	visitCookie = "pv"
	visitMaxUA  = 200
)

var visitMu sync.Mutex

// visitor is the browser tag of this request: the page's cookie, or a new one
// that is set on the response.
func visitor(w http.ResponseWriter, r *http.Request, secret string) string {
	if c, err := r.Cookie(visitCookie); err == nil && validTag(c.Value) {
		return c.Value
	}
	b := make([]byte, 6)
	rand.Read(b)
	tag := hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{
		Name: visitCookie, Value: tag, Path: "/p/" + secret + "/",
		MaxAge: 400 * 24 * 3600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	return tag
}

func validTag(s string) bool {
	if len(s) != 12 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// logVisit adds one line to the page's .visits.log.
func logVisit(folder string, r *http.Request, who, what string, v int64) {
	ua := r.UserAgent()
	if len(ua) > visitMaxUA {
		ua = ua[:visitMaxUA]
	}
	line := struct {
		T    string `json:"t"`
		What string `json:"what"`
		V    int64  `json:"v,omitempty"`
		Who  string `json:"who"`
		IP   string `json:"ip"`
		UA   string `json:"ua"`
	}{time.Now().UTC().Format(time.RFC3339), what, v, who, web.ClientIP(r), ua}
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	visitMu.Lock()
	defer visitMu.Unlock()
	f, err := os.OpenFile(filepath.Join(folder, visitsLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}
