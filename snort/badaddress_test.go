package snort

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A wrong picture address (the store answers with an error page) used to
// count as a failed edit: the pair was paid for, dropped and made again.
// Now Snort asks for the address again and takes the same pair.
func TestWrongAddressKeepsThePaidEdit(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	id := needsCard(t, s, mail, "m31", jobEditing)
	cut := pngBytes(t, testPerson(300, 400))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sig") != "good" {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte("<Error>SignatureDoesNotMatch</Error>"))
			return
		}
		w.Write(cut)
	}))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
	post := func(sig string) *httptest.ResponseRecorder {
		body, ct := jsonBody(map[string]any{"urls": []string{files.URL + "/1.png?sig=" + sig, files.URL + "/2.png?sig=" + sig}})
		return bearer(t, s, "/api/shots/"+id+"~0/edit", s.routineToken(), body, ct)
	}
	shot := func() shotJob {
		s.sp.mu.Lock()
		defer s.sp.mu.Unlock()
		return s.talkByID(id).Shots[0]
	}
	if rec := post("bad"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "do not generate again") {
		t.Fatalf("wrong address: %d %s", rec.Code, rec.Body)
	}
	if j := shot(); j.State != jobEditing || j.Tries != 0 {
		t.Fatalf("a wrong address counted as a failed edit: %+v", j)
	}
	if rec := post("good"); rec.Code != 200 {
		t.Fatalf("right address: %d %s", rec.Code, rec.Body)
	}
	if j := shot(); j.State != jobChecking || j.Creations != 2 {
		t.Fatalf("the same pair was not taken: %+v", j)
	}
}
