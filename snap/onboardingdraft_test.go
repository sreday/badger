package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// What Snort uses to send the onboarding draft itself: find the draft by
// subject and Bcc, send it once, get the sent message's id. A draft that is
// gone (sent by somebody else, deleted) is "not sent", not an error.
func TestWaitingDraftIsFoundAndSentOnce(t *testing.T) {
	var mu sync.Mutex
	drafts := map[string][2]string{ // id -> subject, bcc
		"d1": {"Re: something else", "jane@example.com"},
		"d2": {"Info for speakers - Acme Conf", "Jane Doe <jane@example.com>, joe@example.com"},
	}
	sends, filed := 0, 0
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch p := r.URL.Path; {
		case p == "/drafts" && r.Method == "GET":
			var list []map[string]any
			for _, id := range []string{"d1", "d2"} {
				if _, ok := drafts[id]; ok {
					list = append(list, map[string]any{"id": id, "message": map[string]any{"id": "m-" + id, "threadId": "t-" + id}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"drafts": list})
		case p == "/drafts/send":
			var in struct{ ID string }
			json.NewDecoder(r.Body).Decode(&in)
			if _, ok := drafts[in.ID]; !ok {
				http.Error(w, `{"error":{"code":404}}`, 404)
				return
			}
			delete(drafts, in.ID)
			sends++
			json.NewEncoder(w).Encode(map[string]any{"id": "sent-9", "threadId": "t-" + in.ID})
		case strings.HasPrefix(p, "/drafts/"):
			d := drafts[strings.TrimPrefix(p, "/drafts/")]
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"payload": map[string]any{"headers": []map[string]string{
				{"name": "Subject", "value": d[0]}, {"name": "Bcc", "value": d[1]}}}}})
		case p == "/threads/t-d2/modify":
			filed++
			w.Write([]byte(`{}`))
		case p == "/messages":
			json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "sent-9"}, {"id": "sent-3"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gm.Close()
	s, err := testNew(t, Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@example.com", Every: time.Hour, TZ: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API = gm.URL
	s.gmail.Gap = 0

	// Without the right to send, it says so (Snort shows it on the card).
	if _, err := s.WaitingDraft("Info for speakers", []string{"jane@example.com"}); err == nil || !strings.Contains(err.Error(), "Reconnect Google") {
		t.Fatalf("no right, no word: %v", err)
	}
	s.google.tok = googleToken{RefreshToken: "r", Scope: scopeModify}

	if id, err := s.WaitingDraft("info for speakers", []string{"JOE@example.com", "jane@example.com"}); err != nil || id != "d2" {
		t.Fatalf("draft: %q %v", id, err)
	}
	if id, _ := s.WaitingDraft("Info for speakers", []string{"nobody@example.com"}); id != "" {
		t.Fatalf("a draft to somebody else matched: %q", id)
	}
	msg, sent, err := s.SendDraft("d2")
	if err != nil || !sent || msg != "sent-9" || filed != 1 {
		t.Fatalf("send: %q %v %v, filed %d", msg, sent, err, filed)
	}
	if msg, sent, err := s.SendDraft("d2"); err != nil || sent || msg != "" {
		t.Fatalf("a draft that is gone: %q %v %v", msg, sent, err)
	}
	if sends != 1 {
		t.Fatalf("Gmail sent %d mails", sends)
	}
	if id, _ := s.WaitingDraft("Info for speakers", []string{"jane@example.com"}); id != "" {
		t.Fatal("the sent draft is still found")
	}
	if ids, err := s.MailIDs("in:sent", 5); err != nil || len(ids) != 2 || ids[0] != "sent-9" {
		t.Fatalf("ids: %v %v", ids, err)
	}
}
