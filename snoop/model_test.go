package snoop

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The read reports its model; the server compares it with the expected one.
func TestReadModelCheck(t *testing.T) {
	s := newTestServer(t)
	logged := captureLog(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.claude.eventsAt = now
	answer := func(id, model string) {
		t.Helper()
		talked(s, id, now)
		c, _ := s.store.Get(id)
		_, hash := s.claudeInput(&c)
		body, _ := json.Marshal(map[string]any{"model": model, "calls": []map[string]any{{"id": id, "read": hash, "summary": "Alex wants a booth."}}})
		r := httptest.NewRequest("POST", "/api/claude/answers", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+s.claude.token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"applied":1`) {
			t.Fatalf("answers = %d %s", w.Code, w.Body)
		}
	}
	page := func(id string) string {
		r := httptest.NewRequest("GET", "/admin/call/"+id, nil)
		r.SetBasicAuth("", "pw")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Body.String()
	}

	// No expected model set: no check.
	s.cfg.ReadModel = ""
	answer("c1", "model-small-1")
	if strings.Contains(page("c1"), "expected") || strings.Contains(logged.String(), "expected") {
		t.Error("no expected model, but a mismatch was shown or logged")
	}

	// Expected by the beginning of its id.
	s.cfg.ReadModel = "model-big"
	if !strings.Contains(page("c1"), "read by model-small-1, expected model-big") {
		t.Error("the call read by another model should carry the pill")
	}
	answer("c2", "model-big-2")
	if strings.Contains(page("c2"), "expected model-big") || strings.Contains(logged.String(), "expected") {
		t.Errorf("the expected model was flagged: %s", logged)
	}
	answer("c3", "model-small-1")
	if n := strings.Count(logged.String(), `answered by model "model-small-1", expected "model-big"`); n != 1 {
		t.Errorf("want one log line for the mismatch, got %d:\n%s", n, logged)
	}
	answer("c4", "")
	if !strings.Contains(page("c4"), "gave no name, expected model-big") {
		t.Error("a read that names no model should be flagged when one is expected")
	}
}
