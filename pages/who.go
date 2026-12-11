package pages

// Who: the story of a page's shared notes, for the people looking at it.
//
//	GET /p/<secret>/live/log   {"you":2,"log":[{"t":"...","v":7,"user":2,"change":{...}}]}
//
// It joins the two logs kept next to the page: .live.log (what changed, by
// version) and .visits.log (which browser made that version). Browsers are
// shown as numbers only: user 1 is the first browser that ever changed the
// page, user 2 the second, and so on, so the numbers never move. No address,
// no cookie value and no browser description leaves the server. A change from
// before visits were logged has user 0. "you" is the number of the browser
// asking, or 0 if it has not changed anything yet.

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
)

const whoMax = 500 // newest changes sent

type whoLine struct {
	T      string          `json:"t"`
	V      int64           `json:"v"`
	User   int             `json:"user"`
	Change json.RawMessage `json:"change"`
}

func eachLine(path string, f func([]byte)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	sc.Buffer(make([]byte, 0, 64<<10), liveMaxBody+1024)
	for sc.Scan() {
		f(sc.Bytes())
	}
}

// Log answers GET /p/{secret}/live/log.
func (l *Live) Log(w http.ResponseWriter, r *http.Request) {
	_, folder := l.page(r)
	if folder == "" {
		http.NotFound(w, r)
		return
	}
	num := map[string]int{} // browser tag -> user number
	byV := map[int64]int{}  // version -> user number
	visitMu.Lock()
	eachLine(filepath.Join(folder, visitsLog), func(b []byte) {
		var v struct {
			What string `json:"what"`
			V    int64  `json:"v"`
			Who  string `json:"who"`
		}
		if json.Unmarshal(b, &v) != nil || v.What != "change" || v.Who == "" {
			return
		}
		if num[v.Who] == 0 {
			num[v.Who] = len(num) + 1
		}
		byV[v.V] = num[v.Who]
	})
	visitMu.Unlock()

	out := struct {
		You int       `json:"you"`
		Log []whoLine `json:"log"`
	}{Log: []whoLine{}}
	l.mu.Lock()
	eachLine(filepath.Join(folder, liveLog), func(b []byte) {
		var c whoLine
		if json.Unmarshal(b, &c) != nil {
			return
		}
		c.User = byV[c.V]
		out.Log = append(out.Log, c)
	})
	l.mu.Unlock()
	if len(out.Log) > whoMax {
		out.Log = out.Log[len(out.Log)-whoMax:]
	}
	if c, err := r.Cookie(visitCookie); err == nil {
		out.You = num[c.Value]
	}
	b, _ := json.Marshal(out)
	sendJSON(w, b)
}
